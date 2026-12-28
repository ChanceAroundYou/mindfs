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

const projectCorrectionFactEvent = "project_correction_fact"

var errProjectRepairNoNewFact = errors.New("project repair: no new verifiable fact; inspect the previous result instead of redispatching")

// Called after the node UPDATE acquires the SQLite writer lock. The fact and
// queue transition commit together, including when the process crashes.
func guardProjectRepairFactTx(ctx context.Context, tx *sql.Tx, run *Runflow, row RunflowNode, now time.Time) error {
	var previous int
	var latest string
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(e.created_at),'') FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND e.node_id=? AND ((e.type=? AND json_extract(e.payload_json,'$.project_repair_fact') IS NOT NULL) OR (e.type=? AND json_extract(e.payload_json,'$.reason') IN ('project_repair','project_resume')) OR e.type=?)`, run.TaskID, row.NodeID, projectCorrectionFactEvent, WorkflowEventNodeRetried, correctionQueued).Scan(&previous, &latest)
	if err != nil {
		return err
	}
	src, _ := ctx.Value(projectRepairSourceKey{}).(projectRepairSource)
	src.Kind, src.ID = strings.TrimSpace(src.Kind), strings.TrimSpace(src.ID)
	fact := "legacy"
	if src.Kind != "" || src.ID != "" || src.Seq != 0 {
		var content, at string
		switch src.Kind {
		case "user_message":
			if src.ID == "" || src.Seq != 0 {
				return ErrProjectActionSubmitInvalid
			}
			err = tx.QueryRowContext(ctx, `SELECT json_extract(brief_json,'$.trigger.user_message.body'), COALESCE(NULLIF(json_extract(brief_json,'$.trigger.user_message.at'),''),created_at) FROM router_decisions WHERE task_id=? AND trigger_kind=? AND json_extract(brief_json,'$.trigger.user_message.id')=? ORDER BY created_at LIMIT 1`, run.TaskID, string(RouterTriggerUserMessage), src.ID).Scan(&content, &at)
		case "dependency", "failure":
			if src.ID == "" || src.Seq <= 0 {
				return ErrProjectActionSubmitInvalid
			}
			var typ, node, payload, output, status string
			var gen int
			err = tx.QueryRowContext(ctx, `SELECT e.type,e.node_id,e.payload_json,e.created_at,n.output_json,n.status,n.execution_gen FROM runflow_events e JOIN runflows r ON r.id=e.run_id JOIN runflow_nodes n ON n.id=e.node_run_id AND n.run_id=e.run_id AND n.node_id=e.node_id WHERE r.task_id=? AND e.run_id=? AND e.seq=?`, run.TaskID, src.ID, src.Seq).Scan(&typ, &node, &payload, &at, &output, &status, &gen)
			if err == nil {
				var p map[string]any
				if json.Unmarshal([]byte(payload), &p) != nil {
					return ErrProjectActionSubmitInvalid
				}
				eventGen, ok := toInt(p["execution_gen"])
				if !ok || eventGen != gen {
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
					if !projectDependencyBlocked(row) || !linked || typ != WorkflowEventNodeSucceeded || status != RunflowNodeSuccess {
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
			return fmt.Errorf("%w: evidence source not found", ErrProjectActionSubmitInvalid)
		}
		if err != nil {
			return err
		}
		if strings.TrimSpace(content) == "" {
			return fmt.Errorf("%w: source has no verifiable content", ErrProjectActionSubmitInvalid)
		}
		// User requirements and failure evidence must postdate the latest
		// correction anywhere in this task. Dependency results are scoped to
		// their target, since one dependency can unblock several nodes.
		if src.Kind != "dependency" {
			err = tx.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(e.created_at),'') FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND ((e.type=? AND json_extract(e.payload_json,'$.project_repair_fact') IS NOT NULL) OR (e.type=? AND json_extract(e.payload_json,'$.reason') IN ('project_repair','project_resume')) OR e.type=?)`, run.TaskID, projectCorrectionFactEvent, WorkflowEventNodeRetried, correctionQueued).Scan(&previous, &latest)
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
			return errProjectRepairNoNewFact
		}
		if src.Kind == "failure" {
			// The same counterexample under a genuinely new user requirement
			// belongs to that requirement version, not the earlier one.
			var requirement, requirementAt string
			e := tx.QueryRowContext(ctx, `SELECT json_extract(brief_json,'$.trigger.user_message.body'),COALESCE(NULLIF(json_extract(brief_json,'$.trigger.user_message.at'),''),created_at) FROM router_decisions WHERE task_id=? AND trigger_kind=? AND json_valid(brief_json) AND json_type(brief_json,'$.trigger.user_message.body')='text' ORDER BY created_at DESC,id DESC LIMIT 1`, run.TaskID, string(RouterTriggerUserMessage)).Scan(&requirement, &requirementAt)
			if e != nil && !errors.Is(e, sql.ErrNoRows) {
				return e
			}
			if e == nil {
				if parseRouterTime(requirementAt).After(parseRouterTime(at)) {
					return errProjectRepairNoNewFact
				}
				content = projectPayloadHash(strings.TrimSpace(requirement)) + ":" + content
			}
		}
		fact = src.Kind + ":" + projectPayloadHash(strings.TrimSpace(content))
		var consumed int
		if src.Kind == "failure" {
			err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND e.type=? AND json_extract(e.payload_json,'$.project_repair_fact')=?`, run.TaskID, projectCorrectionFactEvent, fact).Scan(&consumed)
		} else {
			err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND e.node_id=? AND e.type=? AND json_extract(e.payload_json,'$.project_repair_fact')=?`, run.TaskID, row.NodeID, projectCorrectionFactEvent, fact).Scan(&consumed)
		}
		if err != nil {
			return err
		}
		if consumed > 0 {
			return errProjectRepairNoNewFact
		}
	} else {
		// A renamed node or a fresh Run is not evidence. Without a source,
		// permit only one unstructured dispatch across the task.
		var taskPrevious int
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND ((e.type=? AND json_extract(e.payload_json,'$.project_repair_fact') IS NOT NULL) OR (e.type=? AND json_extract(e.payload_json,'$.reason') IN ('project_repair','project_resume')) OR e.type=?)`, run.TaskID, projectCorrectionFactEvent, WorkflowEventNodeRetried, correctionQueued).Scan(&taskPrevious)
		if err != nil {
			return err
		}
		var effectCount int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_events WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.kind')='request_repair'`, run.TaskID).Scan(&effectCount); err != nil {
			return err
		}
		if taskPrevious > 0 || effectCount > 0 {
			return errProjectRepairNoNewFact
		}
	}
	_, err = appendRunflowEventTx(ctx, tx, RunflowEvent{RunID: run.ID, NodeID: row.NodeID, RunflowNodeID: row.ID, Type: projectCorrectionFactEvent, Payload: map[string]any{"project_repair_fact": fact, "source_kind": src.Kind, "source_id": src.ID, "source_seq": src.Seq}, CreatedAt: now})
	return err
}

// Preview before claiming an action; the write is always rolled back. The
// transaction guard repeats the check at the actual serialization point.
func preflightProjectRepairFact(ctx context.Context, store *TaskStore, run *Runflow, row RunflowNode, source *projectRepairSource) error {
	if source != nil {
		ctx = context.WithValue(ctx, projectRepairSourceKey{}, *source)
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return guardProjectRepairFactTx(ctx, tx, run, row, time.Now().UTC())
}
