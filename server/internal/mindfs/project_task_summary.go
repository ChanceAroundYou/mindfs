package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// projectTaskReview reads the current receipt without settling an in-flight review.
func projectTaskReview(ctx context.Context, store *TaskStore, task Task, run *Runflow) (ProjectDeliveryReview, error) {
	review := ProjectDeliveryReview{Status: "not_requested"}
	exists, err := projectExecTablePresent(ctx, store.db, "project_delivery_reviews")
	if err != nil {
		return review, err
	}
	if !exists {
		for _, table := range []string{"project_review_evidence_missing", "project_review_defects", "project_review_verdicts"} {
			present, checkErr := projectExecTablePresent(ctx, store.db, table)
			if checkErr != nil {
				return review, checkErr
			}
			if present {
				return review, errors.New("project review schema incomplete")
			}
		}
		review.Status = "not_initialized"
		return review, nil
	}
	r, err := scanProjectReview(store.db.QueryRowContext(ctx, `SELECT `+projectReviewCols+` FROM project_delivery_reviews WHERE task_id=? AND run_id=? ORDER BY rowid DESC LIMIT 1`, task.ID, runIDOf(run)))
	if errors.Is(err, sql.ErrNoRows) {
		return review, nil
	}
	return r, err
}

// projectReviewRepairProjection keeps evidence content private while allowing the
// existing source validator to check a pure missing-evidence receipt.
func projectReviewRepairProjection(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, review ProjectDeliveryReview) (map[string]any, error) {
	out := map[string]any{}
	if run == nil {
		return out, nil
	}
	if review.ActionID == "" {
		prior, err := lastOwnerReceipt(ctx, store, task.ID, run.ID)
		if err != nil {
			return nil, err
		}
		if prior.decision == nil || prior.decision.Outcome != "repair" {
			return out, nil
		}
	} else {
		items, err := projectMissingEvidence(ctx, store, review.ActionID, task.ID, run.ID)
		if err != nil {
			return nil, err
		}
		if len(items) > 0 {
			out["evidence_missing"] = true
		}
	}
	inspectRepairOptions(ctx, svc, store, task, run, review, out)
	delete(out, "evidence_missing")
	delete(out, "verdict")
	return out, nil
}

// An owner decision and a subsequent review have independent reasons for
// being unavailable. Keep the review verdict, and explain how to re-evaluate
// the decision without granting a source or reclassifying mixed evidence.
func inspectRepairOptions(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, r ProjectDeliveryReview, out map[string]any) {
	inspectReviewSource(ctx, svc, store, task, run, r, out)
	if run == nil || out["repair_source"] != nil {
		return
	}
	reason := out["repair_blocked_reason"]
	if out["evidence_missing"] != nil && (reason == "unavailable" || reason == "stale_version") &&
		r.Status == "failed" && r.RunRevision == run.Revision && r.GraphHash == run.GraphHash &&
		task.ArchivedAt == "" && !isTerminalStatus(task.Status) {
		if e, err := readReviewEvidence(ctx, store, r); err == nil && e.missing && (e.Mixed || e.defect) {
			out["repair_blocked_reason"] = "mixed_evidence"
			out["repair_next"] = "缺证与其他发现混合，不能按纯缺证补证。请核实具体问题与交付证据。"
		}
	}
	if out["repair_blocked_reason"] != "mixed_evidence" {
		return
	}
	prior, err := lastOwnerReceipt(ctx, store, task.ID, run.ID)
	if err != nil || prior.decision == nil {
		return
	}
	switch prior.decision.Outcome {
	case "supplement":
		out["repair_next"] = "负责人 supplement 只登记缺口。混合复核不能直接补证。核读完整交付和依赖，取得新证据后复核，或引用明确指向本卡的新用户要求。"
	case "repair":
		out["repair_next"] = "混合复核不能直接补证。请查 owner_evidence 重新核对当前版本及原返修回执。仅在缺陷仍成立且该提交未派发时，按最新 snapshot 登记 repair，再查 review。"
	}
}

func projectReadRepairSource(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow) (*projectRepairSource, error) {
	review, err := projectTaskReview(ctx, store, task, run)
	if err != nil {
		return nil, err
	}
	projection, err := projectReviewRepairProjection(ctx, svc, store, task, run, review)
	if err != nil {
		return nil, err
	}
	if source, ok := projection["repair_source"].(projectRepairSource); ok {
		return &source, nil
	}
	return nil, nil
}

// The list is a batched read. Only the exact card verifies a wake source.
func projectBatchAdvice(progress, review map[string]any) (string, string) {
	state, _ := review["state"].(string)
	action, step := projectTaskAdvice(progress, state, false)
	if action == "wait" {
		return "inspect_task", "verify the current execution and wait_sources on the exact task before waiting"
	}
	return action, step
}

// A single recommendation feeds both progress and the exact card. Only the
// latter can use the acceptance preflight and an independently verified source.
func projectTaskAdvice(progress map[string]any, recovery string, hasSource bool) (string, string) {
	if progress["run_state"] == "conflict" || progress["execution_state"] == "conflict" {
		return "reconcile", "reconcile task and execution Run bindings"
	}
	if progress["run_state"] == "unavailable" || recovery == "unavailable" {
		return "inspect_action", "verify the missing state before acting"
	}
	if progress["pending_action"] == true || recovery == "approval_pending" || recovery == "action_running" || recovery == "action_unknown" || recovery == "completion_unknown" || recovery == "completion_applied" {
		return "inspect_action", "inspect the existing approval or action receipt before taking another action"
	}
	switch recovery {
	case "completed":
		return "project_archive_task", "already completed; archive only if requested or within the agreed scope"
	case "archived", "cancelled":
		return "none", ""
	}
	if progress["prior_run_active"] == true {
		return "inspect_nodes", "check active nodes from an earlier Run before starting more work"
	}
	switch progress["execution_state"] {
	case "running":
		return "wait", "wait for current Run nodes and verify their receipts"
	case "waiting":
		return "inspect_waiting", "resolve the current Run node waiting condition"
	case "task_finished":
		return "none", ""
	}
	switch recovery {
	case "review_running":
		return "wait", "wait for the current review receipt"
	case "review_unknown":
		return "inspect_review", "inspect the original review before retrying"
	}
	// A parked node is unfinished work. An older review cannot make it
	// ready for completion or establish a new defect on this attempt.
	if counts, ok := progress["nodes"].(map[string]int); ok && counts["parked"] > 0 {
		return "inspect_nodes", "inspect the parked node result before deciding whether to continue"
	}
	if recovery == "owner_block" && (progress["execution_state"] == "blocked" || progress["execution_state"] == "recovery_required" || progress["execution_state"] == "cancelled") {
		return "inspect_nodes", "inspect current node receipts; re-evaluate the earlier owner block separately"
	}
	if recovery == "owner_block" {
		return "inspect_owner_evidence", "inspect the previous owner decision"
	}
	if (ProjectAcceptanceRecovery{State: recovery}).ready() {
		return "project_complete_task", "request completion after verifying acceptance"
	}
	if hasSource {
		return "project_request_repair", "check the issue and request only the indicated correction"
	}
	switch progress["execution_state"] {
	case "blocked", "recovery_required", "cancelled", "pending":
		step, _ := progress["next_step"].(string)
		return "inspect_nodes", step
	}
	if progress["run_state"] == "no_current_run" {
		switch progress["proposal_receipt"] {
		case "received":
			return "router_capabilities", "check router_start_runflow for this card; the workspace owner can start now if ready"
		case "consumed", "processed":
			return "inspect_task", "proposal reached a dialog turn; check its action receipt and current Run before resubmitting"
		case "revoked":
			return "inspect_task", "proposal revoked; verify the original request before acting"
		}
		return "inspect_task", "inspect the direct exchange or launch state"
	}
	if recovery == "" {
		return "inspect_task", "check the exact card before deciding"
	}
	return "inspect_owner_evidence", "inspect acceptance and repair requirements"
}

func projectTaskSummary(ctx context.Context, svc *Service, store *TaskStore, task Task, progress, row map[string]any) map[string]any {
	captureProjectWorker(ctx, store, task.ID, nil, nil)
	out := map[string]any{"advisory": true}
	row["execution_state"] = "unavailable"
	run, err := projectBoundRun(ctx, store, task.ID)
	progressRun, _ := progress["run_id"].(string)
	if progress["run_state"] == "unavailable" || err != nil && !errors.Is(err, ErrProjectCutoverTargetMismatch) {
		out["state"], out["next_action"], out["next_step"] = "unavailable", "inspect_task", "retry the task snapshot"
		return out
	}
	if err != nil || progress["run_state"] == "conflict" || progressRun != runIDOf(run) || run != nil && progress["revision"] != run.Revision {
		out["state"], out["next_action"], out["next_step"] = "conflict", "reconcile", "reconcile task and execution Run bindings"
		return out
	}
	if hint := projectCloseoutRun(ctx, store, task.ID); hint != nil && hint.RunID == progressRun {
		row["execution"], row["execution_state"] = hint, "known"
		if run != nil {
			captureProjectWorker(ctx, store, task.ID, run, out)
		}
	}
	if run != nil {
		if IsBuiltInWorkflowID(run.WorkflowID) && projectTaskUsesRoot(task) {
			out["task_workspace"] = "project_root: omit task_id and worktree_id for project Git and file reads"
		}
		out["current_run"] = map[string]any{"run_id": run.ID, "revision": run.Revision, "graph_hash": run.GraphHash}
	}
	if task.Status == StatusPending && task.ArchivedAt == "" && durableDispositionTarget(svc.taskPilot(task.RootID, task.ID)) {
		out["owner_exception"] = map[string]string{"tool": "project_disposition", "kind": "force_close", "preflight": "inspect disposition, verify idle and record risk; no acceptance implied"}
	}
	review, err := projectTaskReview(ctx, store, task, run)
	if err != nil {
		out["state"], out["next_action"], out["next_step"] = "unavailable", "inspect_review", "inspect the current review receipt"
		return out
	}
	state := "no_record"
	if review.Status == "not_initialized" {
		state = "unknown"
	} else if review.Status != "not_requested" {
		state = reviewDisplayState(task.RootID, review)
		if run != nil && (review.RunRevision != run.Revision || review.GraphHash != run.GraphHash) && review.Status != "running" {
			state = "review_stale"
		}
	}
	if state == "no_record" {
		if snapshot, ok := progress["review"].(map[string]any); ok && snapshot["state"] == "review_stale" {
			state = "review_stale"
		}
	}
	out["review"] = map[string]any{"state": state}
	recovery, gap := svc.acceptanceRecovery(ctx, store, task, run, review)
	if recovery.State != "" {
		acceptance := map[string]any{"state": recovery.State, "ready": recovery.ready()}
		if gap != nil {
			reason, _ := redactRouterReadContent(gap.Error())
			acceptance["gap"], _ = truncateRouterReadContent(reason, 512)
		}
		out["acceptance"] = acceptance
	}
	repair, err := projectReviewRepairProjection(ctx, svc, store, task, run, review)
	if err != nil {
		repair = map[string]any{"repair_blocked_reason": "unavailable"}
	}
	if len(repair) > 0 {
		out["repair"] = repair
	}
	out["state"] = "ok"
	_, hasSource := repair["repair_source"]
	out["next_action"], out["next_step"] = projectTaskAdvice(progress, recovery.State, hasSource)
	attachProjectFollowthrough(ctx, svc, store, task, run, review, recovery, progress, out)
	return out
}

func projectMissingEvidence(ctx context.Context, store *TaskStore, action, task, run string) ([]string, error) {
	exists, err := projectExecTablePresent(ctx, store.db, "project_review_evidence_missing")
	if err != nil || !exists {
		return nil, err
	}
	var raw string
	err = store.db.QueryRowContext(ctx, `SELECT missing_json FROM project_review_evidence_missing WHERE action_id=? AND task_id=? AND run_id=?`, action, task, run).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var items []string
	err = json.Unmarshal([]byte(raw), &items)
	return items, err
}
