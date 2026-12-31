package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// Persist only the shape of the accepted verdict. Older receipts retained
// verdict alone and merged missing into findings, so cannot prove a defect.
type reviewVerdict struct {
	Verdict string `json:"verdict,omitempty"`
	Version int    `json:"evidence_version,omitempty"`
	Mixed   bool   `json:"mixed,omitempty"`
	Refresh bool   `json:"refresh,omitempty"`
}

func reviewOutputReceipt(raw string, refresh bool) reviewVerdict {
	var v struct {
		Verdict           string `json:"verdict"`
		Findings, Missing []string
		Evidence          []string `json:"evidence_missing"`
	}
	_ = json.Unmarshal([]byte(raw), &v) // already accepted by parseProjectReviewOutput
	mixed := len(v.Missing) > 0 && len(v.Findings) > 0 || len(v.Evidence) > 0 && len(projectPureEvidenceMissing(raw)) == 0
	return reviewVerdict{Verdict: v.Verdict, Version: 1, Mixed: mixed, Refresh: refresh}
}

type reviewEvidence struct {
	reviewVerdict
	defect, missing, ownerRepair bool
}

func readReviewEvidence(ctx context.Context, store *TaskStore, r ProjectDeliveryReview) (reviewEvidence, error) {
	var e reviewEvidence
	var raw string
	err := store.db.QueryRowContext(ctx, `SELECT
 COALESCE((SELECT verdict_json FROM project_review_verdicts WHERE action_id=?),'{}'),
 EXISTS(SELECT 1 FROM project_review_defects WHERE action_id=? AND task_id=? AND run_id=?),
 EXISTS(SELECT 1 FROM project_review_evidence_missing WHERE action_id=? AND task_id=? AND run_id=?)`,
		r.ActionID, r.ActionID, r.TaskID, r.RunID, r.ActionID, r.TaskID, r.RunID).Scan(&raw, &e.defect, &e.missing)
	if err != nil {
		return e, err
	}
	if err = json.Unmarshal([]byte(raw), &e.reviewVerdict); err != nil {
		return e, err
	}
	if r.RunID != "" && r.Status == "passed" {
		prior, err := lastOwnerReceipt(ctx, store, r.TaskID, r.RunID)
		if err != nil {
			return e, err
		}
		e.ownerRepair = prior.decision != nil && prior.decision.Outcome == "repair"
	}
	return e, nil
}

// Display state also groups malformed pass-with-gaps output under
// review_not_passed. A parser error is not a rejection by the reviewer.
func (e reviewEvidence) rejected(r ProjectDeliveryReview) bool {
	return r.Status == "failed" && (r.Error == errProjectReviewRejected.Error() ||
		r.Error == "" && (len(r.Findings) > 0 || e.Verdict == CompletionVerdictFail || e.Verdict == CompletionVerdictUncertain))
}

// A failed read or malformed response is not a reusable verdict.
func (e reviewEvidence) retryable(r ProjectDeliveryReview) bool {
	return (r.Status == "failed" || r.Status == "unknown") && !e.defect && !e.missing && !e.rejected(r)
}

func (e reviewEvidence) legacy(r ProjectDeliveryReview) bool {
	return !e.defect && !e.missing && e.Version == 0 && !e.Refresh && (e.ownerRepair || e.rejected(r))
}

// Compare the observed predecessor again in the INSERT. Concurrent proposals
// can hold distinct approvals and action IDs even for the same snapshot.
func reviewLaunchGuard(ctx context.Context, store *TaskStore, task, run, action string, now projectReviewSnapshot, retry string) (string, bool, error) {
	prior, err := scanProjectReview(store.db.QueryRowContext(ctx, `SELECT `+projectReviewCols+` FROM project_delivery_reviews WHERE task_id=? AND run_id=? ORDER BY rowid DESC LIMIT 1`, task, run))
	if errors.Is(err, sql.ErrNoRows) && retry == "" {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if prior.ActionID == action {
		return action, false, nil
	}
	same := sameReviewSnapshot(ctx, projectReviewSnapshot{prior.RunRevision, prior.GraphHash, prior.Baseline}, now)
	if retry != "" {
		if !same || retry != prior.ActionID || prior.Status != "failed" {
			return "", false, ErrProjectActionSubmitConflict
		}
		return prior.ActionID, false, nil
	}
	if prior.Status == "running" {
		// Only allow a replay lookup, even if the running row settles before INSERT.
		return action, false, nil
	}
	if run == "" {
		return prior.ActionID, false, nil
	}
	e, err := readReviewEvidence(ctx, store, prior)
	if err != nil {
		return "", false, err
	}
	if same && e.Refresh && !e.retryable(prior) {
		return "", false, ErrProjectActionSubmitConflict
	}
	return prior.ActionID, e.legacy(prior), nil
}

// Reserve the refresh with the launch, before calling the reviewer. Even a
// panic or malformed result must not give the same snapshot another turn.
func insertReviewLaunch(ctx context.Context, db *sql.DB, query string, args []any, action string, refresh bool) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return n, err
	}
	if refresh {
		if _, err = tx.ExecContext(ctx, `INSERT INTO project_review_verdicts(action_id,verdict_json) VALUES(?, '{"refresh":true}')`, action); err != nil {
			return 0, err
		}
	}
	return n, tx.Commit()
}

func inspectReviewSource(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, r ProjectDeliveryReview, out map[string]any) {
	e, err := readReviewEvidence(ctx, store, r)
	if err == nil && e.Verdict != "" {
		out["verdict"] = e.Verdict
	}
	if run == nil {
		return
	}
	prior, ownerErr := lastOwnerReceipt(ctx, store, task.ID, run.ID)
	if ownerErr == nil && prior.decision != nil && prior.decision.Outcome == "repair" && r.Status != "running" {
		src := projectRepairSource{Kind: "owner_repair", ID: prior.action}
		reason := reviewSourceBlock(ctx, svc, store, task, run, src)
		if reason == "" {
			out["repair_source"] = src
			return
		}
		if r.ActionID == "" || reason == "consumed" && !e.defect && !e.missing {
			out["repair_blocked_reason"] = reason
			out["repair_next"] = "核对负责人决定、当前交付版本与已有返修回执。"
			return
		}
	}
	// A successful dispatch advances the node generation. Its exact receipt
	// explains the missing source more precisely than the resulting stale inputs.
	var consumed bool
	if err == nil && (e.defect || e.missing) {
		err = store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runflow_events
 WHERE run_id=? AND type=? AND json_extract(payload_json,'$.source_id')=?
 AND json_extract(payload_json,'$.source_kind') IN ('review_defect','review_missing'))`,
			run.ID, projectCorrectionFactEvent, r.ActionID).Scan(&consumed)
	}
	reason := "unavailable"
	switch {
	case err != nil || task.ArchivedAt != "" || isTerminalStatus(task.Status):
	case r.Status == "running":
		reason = "review_pending"
	case r.Status == "unknown":
		reason = "review_unknown"
	case consumed:
		reason = "consumed"
	case r.RunRevision != run.Revision || r.GraphHash != run.GraphHash:
		reason = "stale_version"
	case e.Mixed && e.defect:
		reason = "mixed_evidence"
	case e.defect && e.missing:
	case e.defect || e.missing:
		src := projectRepairSource{Kind: "review_defect", ID: r.ActionID}
		if e.missing {
			if out["evidence_missing"] == nil {
				break
			}
			src.Kind = "review_missing"
		}
		reason = reviewSourceBlock(ctx, svc, store, task, run, src)
		if reason == "" {
			out["repair_source"] = src
			return
		}
	case r.Status == "passed" && !e.ownerRepair:
		return
	default:
		if err := verifyReviewSourceBaseline(ctx, svc, store, task, run, r.Baseline); err != nil {
			reason = "stale_version"
			break
		}
		switch {
		case e.legacy(r):
			reason = "legacy_unstructured"
		case e.Mixed:
			reason = "mixed_evidence"
		case e.ownerRepair:
			reason = "owner_disagreement"
		case e.Refresh && !e.rejected(r):
			reason = "refresh_failed"
		case e.rejected(r):
			reason = "no_verified_defect"
		default:
			reason = "review_failed"
		}
	}
	out["repair_blocked_reason"] = reason
	out["repair_next"] = map[string]string{
		"unavailable":         "核对卡片状态、停止范围和复核回执，暂不派发。",
		"review_unknown":      "核对原会话是否仍在执行及其回执，确认无在途复核后再申请独审。",
		"review_pending":      "核对原复核会话，等待在途回执，不重复提交。",
		"stale_version":       "核对当前 Run、要求和交付版本，按当前范围提交 project_review。",
		"consumed":            "查看已派发的返修或补证结果，不重复派发同一事实。",
		"budget_exhausted":    "已达返修上限，核对已有结果并报告阻塞。",
		"legacy_unstructured": "旧回执没有可核实的结构化来源。核准完整 delivery_files 和依赖后，按当前版本提交一次 project_review，不填 retry_of。",
		"mixed_evidence":      "缺证与其他发现混合，不能按纯缺证补证。逐项核实并补齐凭据，有新证据后再复核。",
		"owner_disagreement":  "独审通过但负责人判返修。核对分歧，取得新证据前保留阻塞。",
		"no_verified_defect":  "未核实明确缺陷。核对要求、交付范围和文件原行，有新证据后再复核。",
		"refresh_failed":      "取证未形成结论。先核对当前交付，仍需独审且故障已排除时重新调用 project_review，不填 retry_of。",
		"review_failed":       "复核未形成有效结论。排查执行错误后再提交独审。",
	}[reason]
}

// A failed assessment cannot settle an unfinished node. Allow its first
// explicit continuation, preserving the review and the task-wide replay guard.
func guardUnsourcedReviewRepairTx(ctx context.Context, tx *sql.Tx, run *Runflow, continuing bool) error {
	present, err := projectExecTablePresent(ctx, tx, "project_delivery_reviews")
	if err != nil {
		return err
	}
	// Owner decisions belong to task_events, even on installations where
	// no independent review has initialized its optional table.
	var outcome string
	err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT json_extract(payload_json,'$.owner_outcome') FROM task_events
 WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.run_id')=?
 AND json_extract(payload_json,'$.owner_outcome') IS NOT NULL ORDER BY rowid DESC LIMIT 1),'')`, run.TaskID, run.ID).Scan(&outcome)
	if err != nil {
		return err
	}
	review := "passed"
	if present {
		err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT status FROM project_delivery_reviews WHERE task_id=? AND run_id=? ORDER BY rowid DESC LIMIT 1),'passed')`, run.TaskID, run.ID).Scan(&review)
		if err != nil {
			return err
		}
	}
	if continuing && review == "failed" && (outcome == "" || outcome == "supplement") {
		return nil
	}
	if outcome == "block" || outcome == "repair" || review != "passed" {
		return fmt.Errorf("%w: inspect project_inspect(view=review) for repair_source or repair_next", errProjectRepairNoNewFact)
	}
	return nil
}
