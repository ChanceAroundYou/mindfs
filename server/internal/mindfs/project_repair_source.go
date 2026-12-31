package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

type verifiedReviewMissingKey struct{}
type verifiedOwnerRepairKey struct{}

type verifiedOwnerRepair struct{ action, commit, effectDigest string }

func verifyOwnerRepair(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, src *projectRepairSource) (context.Context, error) {
	if run == nil || src.ID == "" || src.Seq != 0 {
		return ctx, ErrProjectActionSubmitInvalid
	}
	prior, err := lastOwnerReceipt(ctx, store, task.ID, run.ID)
	if err != nil {
		return ctx, err
	}
	if prior.action != src.ID || prior.decision == nil || prior.decision.Outcome != "repair" {
		return ctx, ErrProjectActionSubmitInvalid
	}
	ev, err := readOwnerEvidence(ctx, svc, store, task, run, prior)
	if err != nil {
		return ctx, err
	}
	stamp := "owner:" + ev.baseline.Commit + ":" + ev.digest
	if prior.stamp != stamp {
		return ctx, fmt.Errorf("%w: owner delivery version changed", ErrProjectActionSubmitInvalid)
	}
	return context.WithValue(ctx, verifiedOwnerRepairKey{}, verifiedOwnerRepair{prior.action, ev.baseline.Commit, prior.digest}), nil
}

func projectOwnerRepairSourceTx(ctx context.Context, tx *sql.Tx, run *Runflow, src projectRepairSource) (string, string, error) {
	v, ok := ctx.Value(verifiedOwnerRepairKey{}).(verifiedOwnerRepair)
	if !ok || src.ID != v.action || src.Seq != 0 {
		return "", "", ErrProjectActionSubmitInvalid
	}
	var action, digest, outcome, at, current, graph string
	var revision int
	err := tx.QueryRowContext(ctx, `SELECT json_extract(payload_json,'$.action_id'),json_extract(payload_json,'$.digest'),json_extract(payload_json,'$.owner_outcome'),created_at FROM task_events WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.run_id')=? AND json_extract(payload_json,'$.owner_outcome') IS NOT NULL ORDER BY rowid DESC LIMIT 1`, run.TaskID, run.ID).Scan(&action, &digest, &outcome, &at)
	if err != nil {
		return "", "", err
	}
	err = tx.QueryRowContext(ctx, `SELECT e.runflow_id,r.revision,r.graph_hash FROM task_execution_engines e JOIN runflows r ON r.id=e.runflow_id AND r.task_id=e.task_id WHERE e.task_id=? AND e.engine=?`, run.TaskID, EngineWorkflow).Scan(&current, &revision, &graph)
	if err != nil {
		return "", "", err
	}
	if action != v.action || digest != v.effectDigest || outcome != "repair" || current != run.ID || revision != run.Revision || graph != run.GraphHash {
		return "", "", ErrProjectActionSubmitInvalid
	}
	if v.commit == "" {
		return "", "", ErrProjectActionSubmitInvalid
	}
	return v.commit, at, nil
}

// The caller must invoke this before both preflight and actual dispatch.
// Bind the exact persisted baseline to the verification performed outside the
// SQLite writer transaction.
func withVerifiedReviewMissing(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, src *projectRepairSource) (context.Context, error) {
	if src != nil && src.Kind == "owner_repair" {
		return verifyOwnerRepair(ctx, svc, store, task, run, src)
	}
	if src == nil || src.Kind != "review_missing" && src.Kind != "review_defect" {
		return ctx, nil
	}
	if run == nil {
		return ctx, ErrProjectActionSubmitInvalid
	}
	review, err := scanProjectReview(store.db.QueryRowContext(ctx, `SELECT `+projectReviewCols+` FROM project_delivery_reviews WHERE action_id=? AND task_id=? AND run_id=?`, src.ID, task.ID, run.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return ctx, fmt.Errorf("%w: 当前任务与执行版本下找不到这份复核来源。请用 project_inspect(view=review, task=原任务) 核对当前回执，勿重发旧请求", ErrProjectActionSubmitInvalid)
	}
	if err != nil {
		return ctx, err
	}
	if err = verifyReviewSourceBaseline(ctx, svc, store, task, run, review.Baseline); err != nil {
		return ctx, err
	}
	b, err := json.Marshal(review.Baseline)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, verifiedReviewMissingKey{}, src.ID+":"+projectPayloadHash(string(b))), nil
}

func verifyReviewSourceBaseline(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, base ProjectDeliveryBaseline) error {
	path := strings.TrimSpace(task.WorktreePath)
	if path == "" {
		root, e := svc.Roots.GetRoot(task.RootID)
		if e != nil {
			return e
		}
		path = root.RootPath
	}
	if err := VerifyProjectDeliveryBaseline(ctx, path, base); err != nil {
		return err
	}
	if err := verifyProjectReviewInputs(ctx, store, task, run, base); err != nil {
		return err
	}
	if base.NonfileDigest != "" && base.NonfileDigest != projectNonfileDigest(projectNonfileCandidates(ctx, store, task.ID, run.ID)) {
		return ErrProjectActionSubmitInvalid
	}
	return nil
}

// projectPureEvidenceMissing is called only after the strict review parser has
// accepted the object. Legacy output has no evidence_missing field.
func projectPureEvidenceMissing(raw string) []string {
	var v struct {
		Verdict           string
		Findings, Missing []string
		EvidenceMissing   []string `json:"evidence_missing"`
		Defect            json.RawMessage
	}
	if json.Unmarshal([]byte(raw), &v) != nil || v.Verdict != CompletionVerdictUncertain || v.Findings == nil || len(v.Findings) != 0 || v.Missing == nil || len(v.EvidenceMissing) == 0 {
		return nil
	}
	// New reviewers specify the missing proof once. Accept duplicate legacy
	// lists only when they agree exactly, never a subset or a fuzzy match.
	if len(v.Missing) == 0 {
		if string(v.Defect) != "null" {
			return nil
		}
		v.Missing = v.EvidenceMissing
	} else if len(v.Missing) != len(v.EvidenceMissing) || len(v.Defect) > 0 && string(v.Defect) != "null" {
		return nil
	}
	for i := range v.Missing {
		v.Missing[i] = strings.TrimSpace(v.Missing[i])
		v.EvidenceMissing[i] = strings.TrimSpace(v.EvidenceMissing[i])
	}
	sort.Strings(v.Missing)
	sort.Strings(v.EvidenceMissing)
	for i := range v.Missing {
		if v.Missing[i] == "" || v.Missing[i] != v.EvidenceMissing[i] {
			return nil
		}
	}
	return v.Missing
}

func projectReviewMissingSourceTx(ctx context.Context, tx *sql.Tx, run *Runflow, src projectRepairSource) (string, string, error) {
	if src.ID == "" || src.Seq != 0 {
		return "", "", ErrProjectActionSubmitInvalid
	}
	present, err := projectExecTablePresent(ctx, tx, "project_review_evidence_missing")
	if err != nil {
		return "", "", err
	}
	if !present {
		return "", "", fmt.Errorf("%w: no verified review missing", ErrProjectActionSubmitInvalid)
	}
	var running bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_delivery_reviews WHERE task_id=? AND run_id=? AND status='running')`, run.TaskID, run.ID).Scan(&running); err != nil {
		return "", "", err
	}
	if running {
		return "", "", ErrProjectActionSubmitInvalid
	}
	// Filter the joined receipt, never the review itself. An inconsistent
	// latest verdict cannot make a previous missing receipt current again.
	var action, content, at, status, graph, baseline string
	var revision int
	err = tx.QueryRowContext(ctx, `SELECT r.action_id,COALESCE(m.missing_json,''),COALESCE(m.created_at,''),r.status,r.run_revision,r.graph_hash,r.baseline_json
 FROM project_delivery_reviews r LEFT JOIN project_review_evidence_missing m ON m.action_id=r.action_id AND m.task_id=r.task_id AND m.run_id=r.run_id
 AND NOT EXISTS (SELECT 1 FROM project_review_defects d WHERE d.action_id=r.action_id AND d.task_id=r.task_id AND d.run_id=r.run_id)
 AND NOT EXISTS (SELECT 1 FROM project_review_verdicts v WHERE v.action_id=r.action_id AND COALESCE(json_extract(v.verdict_json,'$.mixed'),0)<>0)
	 WHERE r.task_id=? AND r.run_id=? AND r.status<>'running' ORDER BY r.rowid DESC LIMIT 1`, run.TaskID, run.ID).Scan(&action, &content, &at, &status, &revision, &graph, &baseline)
	if err != nil {
		return "", "", err
	}
	var current string
	if err = tx.QueryRowContext(ctx, `SELECT runflow_id FROM task_execution_engines WHERE task_id=? AND engine=?`, run.TaskID, EngineWorkflow).Scan(&current); err != nil {
		return "", "", err
	}
	if action != src.ID || status != "failed" || content == "" || current != run.ID || revision != run.Revision || graph != run.GraphHash {
		return "", "", fmt.Errorf("%w: review mismatch action=%q/%q status=%q content=%t run=%q/%q revision=%d/%d graph=%t", ErrProjectActionSubmitInvalid, action, src.ID, status, content != "", current, run.ID, revision, run.Revision, graph == run.GraphHash)
	}
	verified, _ := ctx.Value(verifiedReviewMissingKey{}).(string)
	if verified != action+":"+projectPayloadHash(baseline) {
		return "", "", fmt.Errorf("%w: review baseline verification mismatch", ErrProjectActionSubmitInvalid)
	}
	fact := "review_missing:" + projectPayloadHash(strings.TrimSpace(content))
	var consumed bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runflow_events WHERE run_id=? AND type=? AND json_extract(payload_json,'$.project_repair_fact')=?)`, run.ID, projectCorrectionFactEvent, fact).Scan(&consumed)
	if err != nil {
		return "", "", err
	}
	if consumed {
		return "", "", errProjectRepairNoNewFact
	}
	return content, at, nil
}

// Availability in the read view has the same identity, baseline, freshness and
// deduplication constraints as dispatch; stale evidence is never advertised.
func projectReviewMissingAvailable(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, src projectRepairSource) bool {
	return reviewSourceBlock(ctx, svc, store, task, run, src) == ""
}

// Review defects use the same baseline and current-run fence as missing evidence.
func projectReviewDefectSourceTx(ctx context.Context, tx *sql.Tx, run *Runflow, src projectRepairSource, old *RunflowNode) (string, string, error) {
	if src.ID == "" || src.Seq != 0 {
		return "", "", ErrProjectActionSubmitInvalid
	}
	present, err := projectExecTablePresent(ctx, tx, "project_review_defects")
	if err != nil || !present {
		return "", "", ErrProjectActionSubmitInvalid
	}
	var action, raw, at, status, graph, baseline, current string
	var revision int
	var running bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_delivery_reviews WHERE task_id=? AND run_id=? AND status='running')`, run.TaskID, run.ID).Scan(&running); err != nil || running {
		return "", "", ErrProjectActionSubmitInvalid
	}
	// Older writers could persist a defect even alongside a missing item.
	var mixed bool
	err = tx.QueryRowContext(ctx, `SELECT r.action_id,COALESCE(d.defect_json,''),COALESCE(d.created_at,''),
 r.status,r.run_revision,r.graph_hash,r.baseline_json,COALESCE(json_extract(v.verdict_json,'$.mixed'),0)
 FROM project_delivery_reviews r
 LEFT JOIN project_review_defects d ON d.action_id=r.action_id AND d.task_id=r.task_id AND d.run_id=r.run_id
 LEFT JOIN project_review_verdicts v ON v.action_id=r.action_id
 WHERE r.task_id=? AND r.run_id=? AND r.status<>'running' ORDER BY r.rowid DESC LIMIT 1`, run.TaskID, run.ID).
		Scan(&action, &raw, &at, &status, &revision, &graph, &baseline, &mixed)
	if err != nil {
		return "", "", err
	}
	if mixed {
		return "", "", ErrProjectActionSubmitInvalid
	}
	if err = tx.QueryRowContext(ctx, `SELECT runflow_id FROM task_execution_engines WHERE task_id=? AND engine=?`, run.TaskID, EngineWorkflow).Scan(&current); err != nil {
		return "", "", err
	}
	verified, _ := ctx.Value(verifiedReviewMissingKey{}).(string)
	var d projectReviewDefect
	if action != src.ID || status != "failed" || current != run.ID || revision != run.Revision || graph != run.GraphHash || verified != action+":"+projectPayloadHash(baseline) || json.Unmarshal([]byte(raw), &d) != nil || d.Identity == "" {
		return "", "", ErrProjectActionSubmitInvalid
	}
	var approved ProjectDeliveryBaseline
	if json.Unmarshal([]byte(baseline), &approved) != nil || approved.Inputs == "" {
		return "", "", ErrProjectActionSubmitInvalid
	}
	inputs, err := projectRepairReviewInputsTx(ctx, tx, run, old, d)
	if err != nil {
		return "", "", err
	}
	if inputs != approved.Inputs {
		return "", "", fmt.Errorf("%w: review inputs changed", ErrProjectActionSubmitInvalid)
	}
	return d.Identity, at, nil
}

func projectReviewDefectAvailable(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, src projectRepairSource) bool {
	return reviewSourceBlock(ctx, svc, store, task, run, src) == ""
}

func reviewSourceBlock(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, src projectRepairSource) string {
	if run == nil || task.ArchivedAt != "" || isTerminalStatus(task.Status) {
		return "unavailable"
	}
	if src.Kind == "owner_repair" {
		prior, err := lastOwnerReceipt(ctx, store, task.ID, run.ID)
		if err == nil && prior.action == src.ID && prior.decision != nil && prior.decision.Outcome == "repair" {
			parts := strings.Split(prior.stamp, ":")
			if len(parts) == 3 && parts[0] == "owner" && parts[1] != "" {
				var consumed bool
				err = store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND e.type=? AND json_extract(e.payload_json,'$.project_repair_fact')=?)`, task.ID, projectCorrectionFactEvent, "owner_repair:"+projectPayloadHash(parts[1])).Scan(&consumed)
				if err != nil {
					return "unavailable"
				}
				if consumed {
					return "consumed"
				}
			}
		}
	}
	ctx, err := withVerifiedReviewMissing(ctx, svc, store, task, run, &src)
	if err != nil {
		return "stale_version"
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return "unavailable"
	}
	defer tx.Rollback()
	var stopped bool
	present, err := projectExecTablePresent(ctx, tx, "stop_scopes")
	if err != nil {
		return "unavailable"
	}
	if present {
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM stop_scopes WHERE task_id=? AND state IN ('sealed','confirmed') AND (terminal=1 OR kind='cancel_task'))`, task.ID).Scan(&stopped); err != nil || stopped {
			return "unavailable"
		}
	}
	var content, at string
	switch src.Kind {
	case "owner_repair":
		content, at, err = projectOwnerRepairSourceTx(ctx, tx, run, src)
	case "review_missing":
		content, at, err = projectReviewMissingSourceTx(ctx, tx, run, src)
		if errors.Is(err, errProjectRepairNoNewFact) {
			return "consumed"
		}
	case "review_defect":
		content, at, err = projectReviewDefectSourceTx(ctx, tx, run, src, nil)
		if err == nil {
			anchor, e := projectReviewDefectLineAnchorTx(ctx, tx, run.TaskID, run.ID, src.ID)
			if e != nil {
				return "unavailable"
			}
			consumed, e := projectRepairAnchorConsumedTx(ctx, tx, run.TaskID, src.Kind, anchor)
			if e != nil {
				return "unavailable"
			}
			if consumed {
				return "consumed"
			}
		}
	default:
		return "unavailable"
	}
	if err != nil {
		return "stale_version"
	}
	var latest, effectAt string
	var consumed bool
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(e.created_at),''),COALESCE(MAX(CASE WHEN e.type=? AND json_extract(e.payload_json,'$.project_repair_fact')=? THEN 1 ELSE 0 END),0) FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND ((e.type=? AND COALESCE(json_extract(e.payload_json,'$.category'),'defect')<>'stage' AND json_extract(e.payload_json,'$.project_repair_fact') IS NOT NULL) OR (e.type=? AND json_extract(e.payload_json,'$.reason') IN ('project_repair','project_resume')) OR e.type=?)`, projectCorrectionFactEvent, src.Kind+":"+projectPayloadHash(strings.TrimSpace(content)), run.TaskID, projectCorrectionFactEvent, WorkflowEventNodeRetried, correctionQueued).Scan(&latest, &consumed)
	if err != nil {
		return "unavailable"
	}
	if consumed {
		return "consumed"
	}
	if src.Kind == "review_defect" || src.Kind == "owner_repair" {
		if err = guardProjectRepairBudgetTx(ctx, tx, run); errors.Is(err, errProjectRepairNoNewFact) {
			return "budget_exhausted"
		} else if err != nil {
			return "unavailable"
		}
	}
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(created_at),'') FROM task_events WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.kind')='request_repair'`, run.TaskID).Scan(&effectAt); err != nil {
		return "unavailable"
	}
	t := parseRouterTime(at)
	if t.IsZero() || latest != "" && !t.After(parseRouterTime(latest)) || effectAt != "" && !t.After(parseRouterTime(effectAt)) {
		return "stale_version"
	}
	return ""
}
