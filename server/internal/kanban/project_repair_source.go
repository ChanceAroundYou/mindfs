package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

type verifiedReviewMissingKey struct{}

// The caller must invoke this before both preflight and actual dispatch.
// Bind the exact persisted baseline to the verification performed outside the
// SQLite writer transaction.
func withVerifiedReviewMissing(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, src *projectRepairSource) (context.Context, error) {
	if src == nil || src.Kind != "review_missing" && src.Kind != "review_defect" {
		return ctx, nil
	}
	if run == nil {
		return ctx, ErrProjectActionSubmitInvalid
	}
	review, err := scanProjectReview(store.db.QueryRowContext(ctx, `SELECT `+projectReviewCols+` FROM project_delivery_reviews WHERE action_id=? AND task_id=? AND run_id=?`, src.ID, task.ID, run.ID))
	if err != nil {
		return ctx, err
	}
	path := strings.TrimSpace(task.WorktreePath)
	if path == "" {
		root, e := svc.Roots.GetRoot(task.RootID)
		if e != nil {
			return ctx, e
		}
		path = root.RootPath
	}
	if err = VerifyProjectDeliveryBaseline(ctx, path, review.Baseline); err != nil {
		return ctx, err
	}
	if err = verifyProjectReviewInputs(ctx, store, task, run, review.Baseline); err != nil {
		return ctx, err
	}
	if review.Baseline.NonfileDigest != "" && review.Baseline.NonfileDigest != projectNonfileDigest(projectNonfileCandidates(ctx, store, task.ID, run.ID)) {
		return ctx, ErrProjectActionSubmitInvalid
	}
	b, err := json.Marshal(review.Baseline)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, verifiedReviewMissingKey{}, src.ID+":"+projectPayloadHash(string(b))), nil
}

// projectPureEvidenceMissing is called only after the strict review parser has
// accepted the object. Legacy output has no evidence_missing field.
func projectPureEvidenceMissing(raw string) []string {
	var v struct {
		Verdict         string   `json:"verdict"`
		Findings        []string `json:"findings"`
		Missing         []string `json:"missing"`
		EvidenceMissing []string `json:"evidence_missing"`
	}
	if json.Unmarshal([]byte(raw), &v) != nil || v.Verdict != CompletionVerdictUncertain || v.Findings == nil || len(v.Findings) != 0 || len(v.Missing) == 0 || len(v.Missing) != len(v.EvidenceMissing) {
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
	var action, content, at, status, graph, baseline string
	var revision int
	err = tx.QueryRowContext(ctx, `SELECT r.action_id,COALESCE(m.missing_json,''),COALESCE(m.created_at,''),r.status,r.run_revision,r.graph_hash,r.baseline_json
 FROM project_delivery_reviews r LEFT JOIN project_review_evidence_missing m ON m.action_id=r.action_id AND m.task_id=r.task_id AND m.run_id=r.run_id
	 WHERE r.task_id=? AND r.run_id=? AND r.status<>'running' ORDER BY r.updated_at DESC,r.rowid DESC LIMIT 1`, run.TaskID, run.ID).Scan(&action, &content, &at, &status, &revision, &graph, &baseline)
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
	if run == nil || task.ArchivedAt != "" || isTerminalStatus(task.Status) {
		return false
	}
	ctx, err := withVerifiedReviewMissing(ctx, svc, store, task, run, &src)
	if err != nil {
		return false
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	present, err := projectExecTablePresent(ctx, tx, "stop_scopes")
	if err != nil {
		return false
	}
	if present {
		var stopped bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM stop_scopes WHERE task_id=? AND state IN ('sealed','confirmed') AND (terminal=1 OR kind='cancel_task'))`, task.ID).Scan(&stopped); err != nil || stopped {
			return false
		}
	}
	content, at, err := projectReviewMissingSourceTx(ctx, tx, run, src)
	if err != nil {
		return false
	}
	var latest, effectAt string
	var consumed bool
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(e.created_at),''),COALESCE(MAX(CASE WHEN e.type=? AND json_extract(e.payload_json,'$.project_repair_fact')=? THEN 1 ELSE 0 END),0) FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND ((e.type=? AND COALESCE(json_extract(e.payload_json,'$.category'),'defect')<>'stage' AND json_extract(e.payload_json,'$.project_repair_fact') IS NOT NULL) OR (e.type=? AND json_extract(e.payload_json,'$.reason') IN ('project_repair','project_resume')) OR e.type=?)`, projectCorrectionFactEvent, "review_missing:"+projectPayloadHash(strings.TrimSpace(content)), run.TaskID, projectCorrectionFactEvent, WorkflowEventNodeRetried, correctionQueued).Scan(&latest, &consumed)
	if err != nil || consumed {
		return false
	}
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(created_at),'') FROM task_events WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.kind')='request_repair'`, run.TaskID).Scan(&effectAt); err != nil {
		return false
	}
	t := parseRouterTime(at)
	return !t.IsZero() && (latest == "" || t.After(parseRouterTime(latest))) && (effectAt == "" || t.After(parseRouterTime(effectAt)))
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
	err = tx.QueryRowContext(ctx, `SELECT r.action_id,COALESCE(d.defect_json,''),COALESCE(d.created_at,''),r.status,r.run_revision,r.graph_hash,r.baseline_json FROM project_delivery_reviews r LEFT JOIN project_review_defects d ON d.action_id=r.action_id AND d.task_id=r.task_id AND d.run_id=r.run_id WHERE r.task_id=? AND r.run_id=? AND r.status<>'running' ORDER BY r.updated_at DESC,r.rowid DESC LIMIT 1`, run.TaskID, run.ID).Scan(&action, &raw, &at, &status, &revision, &graph, &baseline)
	if err != nil {
		return "", "", err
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
	var requirementVersion string
	inputs, err := projectRepairReviewInputsTx(ctx, tx, run, old, &requirementVersion)
	if err != nil {
		return "", "", err
	}
	if inputs != approved.Inputs || d.RequirementVersion == "" || requirementVersion != d.RequirementVersion {
		return "", "", fmt.Errorf("%w: review inputs changed", ErrProjectActionSubmitInvalid)
	}
	return d.Identity, at, nil
}

func projectReviewDefectAvailable(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, src projectRepairSource) bool {
	if run == nil || task.ArchivedAt != "" || isTerminalStatus(task.Status) {
		return false
	}
	ctx, err := withVerifiedReviewMissing(ctx, svc, store, task, run, &src)
	if err != nil {
		return false
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	var stopped bool
	present, err := projectExecTablePresent(ctx, tx, "stop_scopes")
	if err != nil {
		return false
	}
	if present {
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM stop_scopes WHERE task_id=? AND state IN ('sealed','confirmed') AND (terminal=1 OR kind='cancel_task'))`, task.ID).Scan(&stopped); err != nil || stopped {
			return false
		}
	}
	content, at, err := projectReviewDefectSourceTx(ctx, tx, run, src, nil)
	if err != nil {
		return false
	}
	anchor, err := projectReviewDefectLineAnchorTx(ctx, tx, run.TaskID, run.ID, src.ID)
	if err != nil {
		return false
	}
	consumedAnchor, err := projectRepairAnchorConsumedTx(ctx, tx, run.TaskID, "review_defect", anchor)
	if err != nil || consumedAnchor {
		return false
	}
	var latest, effectAt string
	var consumed bool
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(e.created_at),''),COALESCE(MAX(CASE WHEN e.type=? AND json_extract(e.payload_json,'$.project_repair_fact')=? THEN 1 ELSE 0 END),0) FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND ((e.type=? AND COALESCE(json_extract(e.payload_json,'$.category'),'defect')<>'stage' AND json_extract(e.payload_json,'$.project_repair_fact') IS NOT NULL) OR (e.type=? AND json_extract(e.payload_json,'$.reason') IN ('project_repair','project_resume')) OR e.type=?)`, projectCorrectionFactEvent, "review_defect:"+projectPayloadHash(content), run.TaskID, projectCorrectionFactEvent, WorkflowEventNodeRetried, correctionQueued).Scan(&latest, &consumed)
	if err != nil || consumed || guardProjectRepairBudgetTx(ctx, tx, run) != nil {
		return false
	}
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(created_at),'') FROM task_events WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.kind')='request_repair'`, run.TaskID).Scan(&effectAt); err != nil {
		return false
	}
	t := parseRouterTime(at)
	return !t.IsZero() && (latest == "" || t.After(parseRouterTime(latest))) && (effectAt == "" || t.After(parseRouterTime(effectAt)))
}
