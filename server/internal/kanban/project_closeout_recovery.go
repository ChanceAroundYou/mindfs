package kanban

import (
	"context"
	"encoding/json"
	"fmt"
)

// verifyCloseoutReceipt proves that the original effect reached durable storage.
// A review row proves the launch was recorded, not that its verdict passed.
func (r *projectActionResume) verifyCloseoutReceipt(ctx context.Context, p projectCloseoutProposal) error {
	missing := func(reason string) error { return fmt.Errorf("%w: %s", ErrProjectActionSubmitUnknown, reason) }
	switch p.Kind {
	case "archive_task", "request_repair", "record_acceptance":
		return r.verifyProjectEffect(ctx, p)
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
	if state.Generation != p.Generation || claim.BindingHash != projectCutoverBindingDigest(state.Binding) {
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
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	claim, ok, err := loadCutoverClaimTx(ctx, tx, a.RootID, a.TaskID, p.actionID())
	tx.Rollback()
	if err != nil {
		return err
	}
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
		if p.Kind == "review" || p.Kind == "complete_task" {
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
