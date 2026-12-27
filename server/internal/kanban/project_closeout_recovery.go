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
		task, err := r.store.GetTask(ctx, p.Args.TaskID)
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
