package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// projectRepairSource identifies persisted evidence, never a model-authored summary.
type projectRepairSource struct {
	Kind string `json:"kind,omitempty"`
	ID   string `json:"id,omitempty"`
	Seq  int64  `json:"seq,omitempty"`
}
type projectRepairSourceKey struct{}
type projectCorrectionFactKey struct{}
type projectCorrectionOperationKey struct{}
type projectCorrectionActionKey struct{}

const projectCorrectionFactEvent = "project_correction_fact"

var errProjectRepairNoNewFact = errors.New("project repair: no new verifiable fact; inspect the previous result instead of redispatching")

// Called after the node UPDATE acquires the SQLite writer lock. The fact and
// queue transition commit together, including when the process crashes.
func guardProjectRepairFactTx(ctx context.Context, tx *sql.Tx, run *Runflow, row RunflowNode, now time.Time) error {
	var previous int
	var latest string
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(e.created_at),'') FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND e.node_id=? AND ((e.type=? AND COALESCE(json_extract(e.payload_json,'$.category'),'defect')<>'stage' AND json_extract(e.payload_json,'$.project_repair_fact') IS NOT NULL) OR (e.type=? AND json_extract(e.payload_json,'$.reason') IN ('project_repair','project_resume')) OR e.type=?)`, run.TaskID, row.NodeID, projectCorrectionFactEvent, WorkflowEventNodeRetried, correctionQueued).Scan(&previous, &latest)
	if err != nil {
		return err
	}
	src, _ := ctx.Value(projectRepairSourceKey{}).(projectRepairSource)
	src.Kind, src.ID = strings.TrimSpace(src.Kind), strings.TrimSpace(src.ID)
	operation, _ := ctx.Value(projectCorrectionOperationKey{}).(string)
	if operation == "" {
		operation = "repair"
	}
	fact := "legacy"
	anchor := ""
	if src.Kind != "" || src.ID != "" || src.Seq != 0 {
		var content, at string
		switch src.Kind {
		case "owner_repair":
			content, at, err = projectOwnerRepairSourceTx(ctx, tx, run, src)
		case "review_missing":
			content, at, err = projectReviewMissingSourceTx(ctx, tx, run, src)
		case "review_defect":
			content, at, err = projectReviewDefectSourceTx(ctx, tx, run, src, &row)
			if err == nil {
				anchor, err = projectReviewDefectLineAnchorTx(ctx, tx, run.TaskID, run.ID, src.ID)
			}
		case "user_message":
			if src.ID == "" || src.Seq != 0 {
				return ErrProjectActionSubmitInvalid
			}
			err = tx.QueryRowContext(ctx, `SELECT json_extract(brief_json,'$.trigger.user_message.body'), COALESCE(NULLIF(json_extract(brief_json,'$.trigger.user_message.at'),''),created_at) FROM router_decisions WHERE task_id=? AND trigger_kind=? AND json_extract(brief_json,'$.trigger.user_message.id')=? ORDER BY created_at LIMIT 1`, run.TaskID, string(RouterTriggerUserMessage), src.ID).Scan(&content, &at)
			if errors.Is(err, sql.ErrNoRows) {
				content, at, err = projectUserMessageTx(ctx, tx, run.TaskID, src.ID)
			}
		case "dependency", "failure":
			if src.ID == "" || src.Seq <= 0 {
				return ErrProjectActionSubmitInvalid
			}
			var typ, node, sourceNodeID, payload, output, status string
			var gen int64
			err = tx.QueryRowContext(ctx, `SELECT e.type,e.node_id,e.node_run_id,e.payload_json,e.created_at,n.output_json,n.status,n.execution_gen FROM runflow_events e JOIN runflows r ON r.id=e.run_id JOIN runflow_nodes n ON n.id=e.node_run_id AND n.run_id=e.run_id AND n.node_id=e.node_id WHERE r.task_id=? AND e.run_id=? AND e.seq=?`, run.TaskID, src.ID, src.Seq).Scan(&typ, &node, &sourceNodeID, &payload, &at, &output, &status, &gen)
			if err == nil {
				// The target projection was just cleared by the CAS. Use the
				// transaction-verified old snapshot for its own failure.
				if sourceNodeID == row.ID && src.ID == row.RunID {
					data, e := json.Marshal(row.Output)
					if e != nil {
						return e
					}
					output, status, gen = string(data), row.Status, row.ExecutionGen
				}
				var p map[string]any
				if json.Unmarshal([]byte(payload), &p) != nil {
					return ErrProjectActionSubmitInvalid
				}
				eventGen, ok := toInt(p["execution_gen"])
				if !ok || int64(eventGen) != gen {
					return ErrProjectActionSubmitInvalid
				}
				var result map[string]any
				if json.Unmarshal([]byte(output), &result) != nil {
					return ErrProjectActionSubmitInvalid
				}
				if src.Kind == "dependency" {
					linked := false
					for _, edge := range run.Graph.Edges {
						if edge.From == node && edge.To == row.NodeID {
							linked = true
						}
					}
					if src.ID != run.ID || !projectDependencyBlocked(row) || !linked || !parseRouterTime(at).After(row.FinishedAt) || typ != WorkflowEventNodeSucceeded || status != RunflowNodeSuccess {
						return ErrProjectActionSubmitInvalid
					}
					b, e := json.Marshal(result)
					if e != nil || string(b) == "{}" || string(b) == "null" {
						return ErrProjectActionSubmitInvalid
					}
					content = string(b)
				} else {
					if typ != WorkflowEventNodeFailed || status != RunflowNodeFail {
						return ErrProjectActionSubmitInvalid
					}
					counterexample, ok := result["counterexample"].(map[string]any)
					if !ok {
						return fmt.Errorf("%w: structured counterexample required", ErrProjectActionSubmitInvalid)
					}
					path, _ := counterexample["path"].(string)
					actual, _ := counterexample["actual"].(string)
					anchor = projectRepairLineAnchor(path, actual)
					factParts := map[string]string{}
					for _, key := range []string{"command", "input", "actual"} {
						v, ok := counterexample[key].(string)
						if !ok || strings.TrimSpace(v) == "" {
							return ErrProjectActionSubmitInvalid
						}
						factParts[key] = strings.TrimSpace(v)
					}
					b, e := json.Marshal(factParts)
					if e != nil {
						return e
					}
					content = string(b)
				}
			}

		default:
			return ErrProjectActionSubmitInvalid
		}
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: evidence source not found (kind=%q id=%q seq=%d task=%q run=%q); inspect project_inspect(view=review)", ErrProjectActionSubmitInvalid, src.Kind, src.ID, src.Seq, run.TaskID, run.ID)
		}
		if err != nil {
			return fmt.Errorf("project repair evidence validation: %w", err)
		}
		if strings.TrimSpace(content) == "" {
			return fmt.Errorf("%w: source has no verifiable content", ErrProjectActionSubmitInvalid)
		}
		// User requirements and failure evidence must postdate the latest
		// correction anywhere in this task. Dependency results are scoped to
		// their target, since one dependency can unblock several nodes.
		if src.Kind != "dependency" {
			err = tx.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(e.created_at),'') FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND ((e.type=? AND COALESCE(json_extract(e.payload_json,'$.category'),'defect')<>'stage' AND json_extract(e.payload_json,'$.project_repair_fact') IS NOT NULL) OR (e.type=? AND json_extract(e.payload_json,'$.reason') IN ('project_repair','project_resume')) OR e.type=?)`, run.TaskID, projectCorrectionFactEvent, WorkflowEventNodeRetried, correctionQueued).Scan(&previous, &latest)
			if err != nil {
				return err
			}
			var effectCount int
			var effectAt string
			err = tx.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(created_at),'') FROM task_events WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.kind')='request_repair'`, run.TaskID).Scan(&effectCount, &effectAt)
			if err != nil {
				return err
			}
			previous += effectCount
			if parseRouterTime(effectAt).After(parseRouterTime(latest)) {
				latest = effectAt
			}
		}
		// A newly numbered event or Run is not new evidence.
		if previous > 0 && (parseRouterTime(at).IsZero() || !parseRouterTime(at).After(parseRouterTime(latest))) {
			return projectRepairDuplicateTx(ctx, tx, run.TaskID)
		}
		if src.Kind == "failure" {
			// The same counterexample under a genuinely new user requirement
			// belongs to that requirement version, not the earlier one.
			var requirement, requirementAt string
			e := tx.QueryRowContext(ctx, `SELECT json_extract(brief_json,'$.trigger.user_message.body'),COALESCE(NULLIF(json_extract(brief_json,'$.trigger.user_message.at'),''),created_at) FROM router_decisions WHERE task_id=? AND trigger_kind=? AND json_valid(brief_json) AND json_type(brief_json,'$.trigger.user_message.body')='text' ORDER BY created_at DESC,id DESC LIMIT 1`, run.TaskID, string(RouterTriggerUserMessage)).Scan(&requirement, &requirementAt)
			if e != nil && !errors.Is(e, sql.ErrNoRows) {
				return e
			}
			projectRequirement, projectAt, projectErr := projectUserMessageTx(ctx, tx, run.TaskID, "")
			if projectErr != nil && !errors.Is(projectErr, sql.ErrNoRows) {
				return projectErr
			}
			if projectErr == nil && parseRouterTime(projectAt).After(parseRouterTime(requirementAt)) {
				requirement, requirementAt = projectRequirement, projectAt
				e = nil
			}
			if e == nil {
				if parseRouterTime(requirementAt).After(parseRouterTime(at)) {
					return projectRepairDuplicateTx(ctx, tx, run.TaskID)
				}
				content = projectPayloadHash(strings.TrimSpace(requirement)) + ":" + content
			}
		}
		fact = src.Kind + ":" + projectPayloadHash(strings.TrimSpace(content))
		var consumed int
		if src.Kind == "failure" || src.Kind == "review_missing" || src.Kind == "review_defect" || src.Kind == "owner_repair" {
			err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND e.type=? AND json_extract(e.payload_json,'$.project_repair_fact')=?`, run.TaskID, projectCorrectionFactEvent, fact).Scan(&consumed)
		} else {
			err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND e.node_id=? AND e.type=? AND json_extract(e.payload_json,'$.project_repair_fact')=?`, run.TaskID, row.NodeID, projectCorrectionFactEvent, fact).Scan(&consumed)
		}
		if err != nil {
			return err
		}
		if consumed > 0 {
			return projectRepairDuplicateTx(ctx, tx, run.TaskID)
		}
		if anchor != "" {
			consumedAnchor, err := projectRepairAnchorConsumedTx(ctx, tx, run.TaskID, src.Kind, anchor)
			if err != nil {
				return err
			}
			if consumedAnchor {
				return projectRepairDuplicateTx(ctx, tx, run.TaskID)
			}
		}
	} else {
		// Only the explicit continuation of an unfinished attempt may
		// proceed after a failed review. Recheck under the writer lock.
		continuing := operation == "repair" && projectDependencyBlocked(row)
		if err := guardUnsourcedReviewRepairTx(ctx, tx, run, continuing); err != nil {
			return err
		}
		// A renamed node or a fresh Run is not evidence. Without a source,
		// ignore only independently attributable sibling work in this Run.
		taskPrevious, effectCount, err := projectUnsourcedPriorTx(ctx, tx, run, row, continuing)
		if err != nil {
			return err
		}
		if taskPrevious > 0 || effectCount > 0 {
			return projectRepairDuplicateTx(ctx, tx, run.TaskID)
		}
	}
	category := "defect"
	if src.Kind == "review_missing" {
		category = "evidence_missing"
	} else if src.Kind != "owner_repair" && projectDependencyBlocked(row) {
		category = "dependency"
	}
	if category == "defect" {
		if err := guardProjectRepairBudgetTx(ctx, tx, run); err != nil {
			return err
		}
	}
	if now.IsZero() { // Preflight never inserts a speculative event.
		return nil
	}
	receipt := map[string]any{"project_repair_fact": fact, "source_kind": src.Kind, "source_id": src.ID, "source_seq": src.Seq, "category": category, "operation": operation, "execution_gen": row.ExecutionGen + 1}
	if anchor != "" {
		receipt["project_repair_anchor"] = anchor
	}
	if e, ok := ctx.Value(projectEffectKey{}).(projectEffect); ok {
		receipt["action_id"] = e.action
	}
	if action, _ := ctx.Value(projectCorrectionActionKey{}).(string); action != "" {
		receipt["action_id"] = action
	}
	_, err = appendRunflowEventTx(ctx, tx, RunflowEvent{RunID: run.ID, NodeID: row.NodeID, RunflowNodeID: row.ID, Type: projectCorrectionFactEvent, Payload: receipt, CreatedAt: now})
	return err
}

// Only receipts provably belonging to another existing independent branch can
// be ignored. An orphan effect, a renamed node, or an old Run remains a fence.
func projectUnsourcedPriorTx(ctx context.Context, tx *sql.Tx, run *Runflow, row RunflowNode, continuing bool) (int, int, error) {
	independent := []string{}
	if continuing {
		for _, n := range run.Graph.Nodes {
			if n.Kind == NodeKindAgent && projectRepairIndependent(run.Graph, row.NodeID, n.ID) {
				independent = append(independent, n.ID)
			}
		}
	}
	ids, err := json.Marshal(independent)
	if err != nil {
		return 0, 0, err
	}
	// Qualify both logical and physical node identity, and require the row to
	// have existed at the time of the event.
	sibling := `EXISTS(SELECT 1 FROM runflow_nodes n WHERE n.id=e.node_run_id AND n.run_id=e.run_id AND n.node_id=e.node_id AND n.loop_path='' AND n.id<>? AND n.created_at<=e.created_at AND EXISTS(SELECT 1 FROM runflow_nodes target WHERE target.id=? AND target.run_id=e.run_id AND target.node_id=? AND target.created_at<=e.created_at) AND n.node_id IN (SELECT value FROM json_each(?)))`
	var prior int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND ((e.type=? AND COALESCE(json_extract(e.payload_json,'$.category'),'defect')<>'stage' AND json_extract(e.payload_json,'$.project_repair_fact') IS NOT NULL) OR (e.type=? AND json_extract(e.payload_json,'$.reason') IN ('project_repair','project_resume')) OR e.type=?) AND NOT (e.run_id=? AND `+sibling+`)`, run.TaskID, projectCorrectionFactEvent, WorkflowEventNodeRetried, correctionQueued, run.ID, row.ID, row.ID, row.NodeID, string(ids)).Scan(&prior)
	if err != nil {
		return 0, 0, err
	}
	var effects int
	// An action ID must identify exactly one correction fact in this task, and
	// that fact must identify an independent sibling in the effect's Run.
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_events t WHERE t.task_id=? AND t.type='project_effect' AND json_extract(t.payload_json,'$.kind')='request_repair' AND NOT (COALESCE(json_extract(t.payload_json,'$.action_id'),'')<>'' AND COALESCE(json_extract(t.payload_json,'$.run_id'),'')=? AND (SELECT COUNT(*) FROM runflow_events f JOIN runflows r ON r.id=f.run_id WHERE r.task_id=t.task_id AND f.type=? AND json_extract(f.payload_json,'$.action_id')=json_extract(t.payload_json,'$.action_id'))=1 AND EXISTS(SELECT 1 FROM runflow_events e WHERE e.run_id=? AND e.type=? AND json_extract(e.payload_json,'$.action_id')=json_extract(t.payload_json,'$.action_id') AND json_extract(e.payload_json,'$.project_repair_fact') IS NOT NULL AND `+sibling+`))`, run.TaskID, run.ID, projectCorrectionFactEvent, run.ID, projectCorrectionFactEvent, row.ID, row.ID, row.NodeID, string(ids)).Scan(&effects)
	return prior, effects, err
}

// Read-only preview before claiming an action. The
// transaction guard repeats the check at the actual serialization point.
func preflightProjectRepairFact(ctx context.Context, store *TaskStore, run *Runflow, row RunflowNode, source *projectRepairSource) error {
	if source != nil {
		ctx = context.WithValue(ctx, projectRepairSourceKey{}, *source)
	}
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return guardProjectRepairFactTx(ctx, tx, run, row, time.Time{})
}

// The completion record already counts rejected decisions; never increment it
// here. An explicit cap also counts dispatched repairs in this Run so a fresh
// completion rejection can authorize its corresponding retry, but later Runs
// and distinct facts are not frozen by task-wide history. A matching legacy
// retry event and its fact receipt count only once.
func guardProjectRepairBudgetTx(ctx context.Context, tx *sql.Tx, run *Runflow) error {
	max := completionRepairsMaxFor(run)
	// The default completion budget limits automatic retries of the same
	// unresolved completion. It must not become a task-wide ceiling on repairs
	// backed by distinct, verified facts. An explicitly declared MaxRepairs is
	// the author's hard cap and applies to this Run only; a new Run starts a new
	// completion budget just as blockCompletion does.
	explicitBudget := run.Graph.Completion != nil && run.Graph.Completion.MaxRepairs > 0
	if !explicitBudget {
		return nil
	}
	var used int
	err := tx.QueryRowContext(ctx, `SELECT repairs_used FROM task_completion WHERE task_id=? AND run_id=?`, run.TaskID, run.ID).Scan(&used)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if used > max {
		return fmt.Errorf("%w: completion repair limit reached", errProjectRepairNoNewFact)
	}
	var dispatched int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM runflow_events e WHERE e.run_id=? AND ((e.type=? AND COALESCE(json_extract(e.payload_json,'$.category'),'defect')='defect') OR (e.type=? AND json_extract(e.payload_json,'$.reason') IN ('project_repair','project_resume') AND NOT EXISTS(SELECT 1 FROM runflow_events f WHERE f.run_id=e.run_id AND f.node_run_id=e.node_run_id AND f.type=? AND json_extract(f.payload_json,'$.execution_gen')=json_extract(e.payload_json,'$.execution_gen'))))`, run.ID, projectCorrectionFactEvent, WorkflowEventNodeRetried, projectCorrectionFactEvent).Scan(&dispatched)
	if err != nil {
		return err
	}
	if dispatched >= max {
		return fmt.Errorf("%w: completion repair limit %d reached", errProjectRepairNoNewFact, max)
	}
	return nil
}

func projectRepairDuplicateTx(ctx context.Context, tx *sql.Tx, task string) error {
	var run, action string
	var seq int64
	err := tx.QueryRowContext(ctx, `SELECT e.run_id,e.seq,COALESCE(json_extract(e.payload_json,'$.action_id'),'') FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND e.type=? AND COALESCE(json_extract(e.payload_json,'$.category'),'defect')<>'stage' ORDER BY e.created_at DESC,e.seq DESC LIMIT 1`, task, projectCorrectionFactEvent).Scan(&run, &seq, &action)
	if errors.Is(err, sql.ErrNoRows) {
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(json_extract(payload_json,'$.run_id'),''),COALESCE(json_extract(payload_json,'$.action_id'),'') FROM task_events WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.kind')='request_repair' ORDER BY rowid DESC LIMIT 1`, task).Scan(&run, &action)
	} else if err != nil {
		return err
	}
	if action != "" {
		return fmt.Errorf("%w: prior action %s, run %s; inspect its receipt and unresolved evidence", errProjectRepairNoNewFact, action, run)
	}
	if run != "" {
		return fmt.Errorf("%w: prior run %s event %d; inspect its receipt and unresolved evidence", errProjectRepairNoNewFact, run, seq)
	}
	return errProjectRepairNoNewFact
}
