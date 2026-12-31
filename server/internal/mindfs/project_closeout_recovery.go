package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// verifyCloseoutReceipt proves that the original effect reached durable storage.
// A review row proves the launch was recorded, not that its verdict passed.
func (r *projectActionResume) verifyCloseoutReceipt(ctx context.Context, p projectCloseoutProposal) error {
	missing := func(reason string) error { return fmt.Errorf("%w: %s", ErrProjectActionSubmitUnknown, reason) }
	switch p.Kind {
	case "manage", "disposition", "archive_task", "request_repair", "record_acceptance":
		return r.verifyProjectEffect(ctx, p)
	case "control_run":
		if c := p.Args.Control; c != nil && (c.Mode == "pause" || c.Mode == "resume" || c.Mode == "edit" && p.HasWriteReceipt) {
			return r.verifyProjectEffect(ctx, p)
		}
		return r.verifyControlReceipt(ctx, p)
	case "control_node":
		if p.Args.Operation == "resume" || p.Args.Operation == "reconcile" {
			return r.verifyProjectEffect(ctx, p)
		}
		return r.verifyControlReceipt(ctx, p)
	case "schedule_check":
		var ok bool
		err := r.store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM router_events WHERE task_id=? AND run_id=? AND kind=? AND instance_key=? AND json_extract(payload_json,'$.action_id')=?)`, p.Args.TaskID, p.Args.RunID, RouterEventScheduledCheck, "project-check:"+p.actionID(), p.actionID()).Scan(&ok)
		if err != nil || !ok {
			return missing("scheduled check receipt missing")
		}
		return nil
	case "review":
		if p.Args.Reviewer == nil {
			return missing("reviewer missing from approved action")
		}
		var stamp struct {
			Revision int
			Graph    string
			Baseline ProjectDeliveryBaseline
		}
		if json.Unmarshal([]byte(p.Stamp), &stamp) != nil {
			return missing("invalid approved review snapshot")
		}
		if err := projectReviewSchema(ctx, r.store); err != nil {
			return err
		}
		row, err := scanProjectReview(r.store.db.QueryRowContext(ctx, `SELECT `+projectReviewCols+` FROM project_delivery_reviews WHERE action_id=?`, p.actionID()))
		if err != nil {
			return missing("original review receipt unavailable")
		}
		if row.TaskID != p.Args.TaskID || row.RunID != p.Args.RunID || row.Selection != *p.Args.Reviewer || row.Baseline != stamp.Baseline || row.RunRevision != stamp.Revision || row.GraphHash != stamp.Graph {
			return missing("original review receipt does not match approved action")
		}
		switch row.Status {
		case "running", "passed", "failed", "unknown":
			return nil
		}
		return missing("invalid review receipt status")
	case "complete_task":
		receipt, found, err := r.store.GetTaskCompletion(ctx, p.Args.TaskID)
		if err != nil {
			return err
		}
		if !found || receipt.Status != CompletionStatusCompleted || receipt.DecisionID != p.Decision || receipt.RunID != p.Args.RunID {
			return missing("original completion receipt unavailable or mismatched")
		}
		task, err := readAcceptanceTask(ctx, r.store, p.Args.TaskID)
		if err != nil {
			return err
		}
		if task.Status != StatusSuccess {
			return missing("completion receipt does not match current task status")
		}
		return nil
	default:
		return missing("no action-bound durable receipt for " + p.Kind)
	}
}

func (r *projectActionResume) recoverCloseoutClaim(ctx context.Context, p projectCloseoutProposal, claim ProjectCutoverClaim) error {
	unknown := func(reason string) error { return fmt.Errorf("%w: %s", ErrProjectActionSubmitUnknown, reason) }
	if claim.Side != ProjectCutoverSideProject || claim.Generation != p.Generation || claim.BindingRevision != p.Ref.Revision || (claim.State != ProjectCutoverClaimClaimed && claim.State != ProjectCutoverClaimUnknown) {
		return unknown("original claim identity mismatch")
	}
	state, err := r.store.ProjectCutover().ResolveTask(ctx, p.Ref.RootID, p.Args.TaskID)
	if err != nil {
		return err
	}
	if state.Owner != ProjectCutoverSideProject || state.Generation != p.Generation || (claim.RunID != "" && claim.RunID != p.Args.RunID) || claim.BindingHash != projectCutoverBindingDigest(state.Binding) {
		return unknown("original claim binding changed")
	}
	dec, found, err := loadProjectDecisionByID(ctx, r.store, p.Ref.ProjectID, p.Decision)
	if err != nil {
		return err
	}
	if !found || dec.Kind != "project_"+p.Kind || dec.RequestID != p.Decision+":decision" || dec.PayloadJSON != r.snap.Payload {
		return unknown("original project decision missing or mismatched")
	}
	authorized, err := projectActionAuthorized(ctx, r.store, p.Ref, p.actionID(), p.Kind)
	if err != nil {
		return err
	}
	if !authorized {
		return unknown("original action authorization missing")
	}
	if err = r.verifyCloseoutReceipt(ctx, p); err != nil {
		return err
	}
	return settleCutoverExecution(ctx, r.store, state, p.actionID(), ProjectCutoverSideProject, ProjectCutoverOutcomeResolved, r.snap.Payload, p.Args.RunID)
}

// ReconcileInterruptedProjectCloseout only accounts for durable effects. It
// cannot claim an action, dispatch a review, or run completion a second time.
func (s *Service) ReconcileInterruptedProjectCloseout(ctx context.Context, a PendingAsk, user string) error {
	return s.reconcileProjectCloseout(ctx, a, user, nil)
}

func (s *Service) reconcileProjectCloseout(ctx context.Context, a PendingAsk, user string, target *ProjectCutoverState) error {
	if user == "" || s.ApprovalUser() != user || a.UserID != user || a.Status != PendingAskStatusExecutionUnknown || !isProjectCloseoutAction(a.ActionKind) {
		return ErrPendingAskUnauthorized
	}
	store, err := s.taskStore(a.RootID)
	if err != nil {
		return err
	}
	unlock := lockProjectApproval(a.RootID)
	defer unlock()
	r := projectActionResume{svc: s, store: store, ask: a}
	p, err := r.readCloseout(ctx)
	if err != nil {
		return err
	}
	if r.ask.Status != PendingAskStatusExecutionUnknown {
		return ErrPendingAskNotOpen
	}
	ordinaryReview := p.Kind == "review" && p.Args.RunID != "" && p.Args.RetryOf == "" && !p.Args.DirectReply
	if ordinaryReview {
		if err := projectReviewSchema(ctx, store); err != nil {
			return err
		}
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	claim, ok, err := loadCutoverClaimTx(ctx, tx, a.RootID, a.TaskID, p.actionID())
	if err != nil {
		return err
	}
	if target != nil {
		if p.Ref != target.Binding.Ref || p.Owner != target.Binding.OwnerID || p.Generation != target.Generation || a.TaskID != target.TaskID {
			return ErrProjectCutoverTargetMismatch
		}
		state, err := currentCutoverOwnerTx(ctx, tx, a.RootID, a.TaskID, target.Binding)
		if err != nil || state.Owner != ProjectCutoverSideProject || state.Generation != p.Generation || ok && claim.BindingHash != projectCutoverBindingDigest(state.Binding) {
			return ErrProjectCutoverBindingMismatch
		}
	}
	if atomicProjectOperation(p) && (!ok || claim.State != ProjectCutoverClaimResolved) {
		var applied bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM task_events WHERE id=?)", "project-effect:"+p.actionID()).Scan(&applied); err != nil {
			return err
		}
		if !applied {
			return r.settleUnappliedAction(ctx, tx, p, claim, ok)
		}
	}
	if ordinaryReview && (!ok || claim.State != ProjectCutoverClaimResolved) {
		var launched bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM project_delivery_reviews WHERE action_id=?)", p.actionID()).Scan(&launched); err != nil {
			return err
		}
		if !launched {
			return r.settleUnappliedAction(ctx, tx, p, claim, ok)
		}
	}
	tx.Rollback()
	if !ok {
		return ErrProjectActionSubmitUnknown
	}
	if claim.State == ProjectCutoverClaimResolved {
		if claim.Side != ProjectCutoverSideProject || claim.Generation != p.Generation || claim.BindingRevision != p.Ref.Revision || claim.RunID != p.Args.RunID || claim.EvidenceJSON != r.snap.Payload {
			return ErrProjectActionSubmitUnknown
		}
		// All resolved claims are persisted only after successful application,
		// with the original immutable proposal. Review and completion also
		// have independent receipts which must agree with that claim.
		if p.Kind == "review" || p.Kind == "complete_task" || p.Kind == "disposition" || p.Kind == "manage" || p.HasWriteReceipt {
			if err = r.verifyCloseoutReceipt(ctx, p); err != nil {
				return err
			}
		}
	} else if err = r.recoverCloseoutClaim(ctx, p, claim); err != nil {
		return err
	}
	result, err := marshalPendingAskObject(map[string]any{"action_id": p.actionID(), "run_id": p.Args.RunID, "state": string(ProjectActionSubmitProcessed), "started": false, "processed": true})
	if err != nil {
		return err
	}
	now := formatPendingAskTime(NewPendingAskStore(store.db).clock())
	res, err := store.db.ExecContext(ctx, `UPDATE pending_asks SET status='executed', execution_result_json=?,execution_error='', executed_at=?,end_reason='executed',ended_at=?,updated_at=?
 WHERE id=? AND decision_id=? AND status='execution_unknown' AND execution_claim_token=? AND user_id=?`, result, now, now, now, a.ID, a.DecisionID, a.ExecutionClaimToken, user)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrPendingAskNotOpen
	}
	return nil
}

// StartProjectDeliveryReview persists the launch before spawning the reviewer.
// With the approval lock held and no launch row, fail only the original attempt.
// A fresh request still needs the current task, evidence and reviewer checks.
func (r *projectActionResume) settleUnappliedAction(ctx context.Context, tx *sql.Tx, p projectCloseoutProposal, claim ProjectCutoverClaim, found bool) error {
	a, id := r.ask, p.actionID()
	if _, active := runningProjectDeliveryReviews.Load(a.RootID + "\x00" + id); active {
		return ErrProjectActionSubmitUnknown
	}
	binding, ok, err := lookupProjectContext(ctx, tx, a.RootID, p.Ref.ProjectID, ProjectTaskContextKey(a.TaskID))
	if err != nil {
		return err
	}
	if !ok || binding.Ref != p.Ref || binding.OwnerID != p.Owner {
		return ErrProjectActionSubmitUnknown
	}
	state, err := currentCutoverOwnerTx(ctx, tx, a.RootID, a.TaskID, binding)
	if err != nil {
		return err
	}
	if state.Owner != ProjectCutoverSideProject || state.Generation != p.Generation {
		return ErrProjectActionSubmitUnknown
	}
	now := formatPendingAskTime(NewPendingAskStore(r.store.db).clock())
	if found {
		if claim.Side != state.Owner || claim.Generation != p.Generation || claim.BindingRevision != p.Ref.Revision ||
			claim.BindingHash != projectCutoverBindingDigest(binding) || (claim.RunID != "" && claim.RunID != p.Args.RunID) ||
			(claim.State != ProjectCutoverClaimClaimed && claim.State != ProjectCutoverClaimUnknown) {
			return ErrProjectActionSubmitUnknown
		}
		evidence, err := json.Marshal(map[string]string{"state": "not_started", "action_id": id, "previous_evidence": claim.EvidenceJSON})
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE project_task_cutover_claims SET state='resolved', evidence_json=?,run_id=?,updated_at=?
 WHERE root_id=? AND task_id=? AND effect_id=? AND side=? AND generation=? AND binding_revision=? AND binding_hash=? AND state=?`,
			string(evidence), p.Args.RunID, now, a.RootID, a.TaskID, id, claim.Side, claim.Generation, claim.BindingRevision, claim.BindingHash, claim.State)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return ErrProjectActionSubmitUnknown
		}
	}
	reason := "review interrupted before launch"
	guard := ` AND NOT EXISTS (SELECT 1 FROM project_delivery_reviews WHERE action_id=?)
 AND EXISTS (SELECT 1 FROM task_execution_engines e JOIN runflows r ON r.task_id=e.task_id
 WHERE e.task_id=? AND e.engine=? AND r.id=? AND r.id=COALESCE(NULLIF(trim(e.runflow_id),''),
 (SELECT id FROM runflows WHERE task_id=e.task_id ORDER BY created_at DESC,rowid DESC LIMIT 1)))`
	args := []any{id, a.TaskID, EngineWorkflow, p.Args.RunID}
	if atomicProjectOperation(p) {
		reason = "project operation rolled back without applying changes"
		guard = " AND NOT EXISTS (SELECT 1 FROM task_events WHERE id=?)"
		args = []any{"project-effect:" + id}
	}
	res, err := tx.ExecContext(ctx, `UPDATE pending_asks SET status='failed', execution_result_json='{}',
 execution_error=?, executed_at=?,end_reason='failed',ended_at=?,updated_at=?
 WHERE id=? AND decision_id=? AND root_id=? AND task_id=? AND action_kind=? AND status='execution_unknown'
 AND execution_claim_token=? AND user_id=? AND json_extract(action_payload_json,'$.action_id')=?`+guard,
		append([]any{reason, now, now, now, a.ID, a.DecisionID, a.RootID, a.TaskID, "project." + p.Kind, a.ExecutionClaimToken, a.UserID, id}, args...)...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ErrProjectActionSubmitUnknown
	}
	return tx.Commit()
}

// Only these writes commit together with their effect. Git and external actions
// can succeed before a receipt is written, so absence is not proof for them.
func atomicProjectOperation(p projectCloseoutProposal) bool {
	if p.HasWriteReceipt {
		return p.Kind == "request_repair" || p.Kind == "control_run" && p.Args.Control != nil && p.Args.Control.Mode == "edit" ||
			p.Kind == "control_node" && p.Args.Operation == "reconcile"
	}
	if p.Kind == "disposition" {
		return p.Args.Disposition.forced()
	}
	if p.Kind == "manage" && p.Args.Management != nil {
		switch p.Args.Management.Op {
		case "risk", "milestone", "decision", "cancel_check", "reschedule", "update":
			return true
		}
	}
	return false
}
