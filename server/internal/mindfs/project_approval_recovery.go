package mindfs

import (
	"context"
	"errors"
	"time"
)

type projectCompletionPreflightKey struct{}

// ValidateApprovedProjectAction checks the original authorization without changing the card.
// The execution path repeats the checks after acquiring the normal claim.
func (s *Service) ValidateApprovedProjectAction(ctx context.Context, ask PendingAsk, user string) error {
	if s == nil || user == "" || s.ApprovalUser() != user || ask.UserID != user || ask.DecidedUserID != user || !ProjectDecisionActorValid(ask) || ask.DecidedAt == nil || ask.Status != PendingAskStatusApproved || ask.ExpiresAt == nil || !ask.ExpiresAt.After(time.Now()) || ask.ExecutionClaimToken != "" || ask.ExecutionClaimedBy != "" || ask.ExecutionClaimedAt != nil {
		return ErrPendingAskUnauthorized
	}
	store, err := s.taskStore(ask.RootID)
	if err != nil {
		return err
	}
	unlock := lockProjectApproval(ask.RootID)
	defer unlock()
	r := projectActionResume{svc: s, store: store, ask: ask, preflight: true}
	if isProjectCloseoutAction(ask.ActionKind) {
		p, err := r.readCloseout(ctx)
		if err != nil {
			return err
		}
		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		_, found, err := loadCutoverClaimTx(ctx, tx, ask.RootID, ask.TaskID, p.actionID())
		tx.Rollback()
		if err != nil {
			return err
		}
		if found {
			return ErrProjectActionSubmitUnknown
		}
		if _, err = r.checkCloseoutTarget(ctx, p); err != nil {
			return err
		}
		if p.Kind == "complete_task" {
			ctx = context.WithValue(ctx, projectCompletionPreflightKey{}, ask.ID)
		}
		if err := checkManagementPlan(ctx, store, p); err != nil {
			return err
		}
		_, _, stamp, err := checkProjectCloseout(ctx, s, store, p.Ref.RootID, p.Kind, p.Args)
		if err != nil {
			return err
		}
		if p.Kind == "review" {
			if err := validateReviewResume(ctx, s, p, stamp); err != nil {
				return err
			}
		} else if stamp != p.Stamp {
			return ErrProjectActionSubmitConflict
		}
		if r.intent.PilotExpiresNS >= 0 {
			own := NewProjectOwnership(store, p.Ref.NodeID, nil)
			version, err := own.ProjectDecisionVersion(ctx, p.Ref.ProjectID)
			if err != nil {
				return err
			}
			if version != p.Version && !own.OnlyApprovedTaskActions(ctx, p.Ref, p.Owner, p.Args.TaskID, p.Version, version) {
				return ErrProjectDecisionVersionConflict
			}
		}
		return nil
	}
	if ask.ActionKind != PendingAskActionProjectStartWorkflow {
		return ErrPendingAskInvalid
	}
	if err = r.load(ctx); err != nil {
		return err
	}
	executor, err := newProjectRunflowActionExecutor(s, store, ask.RootID)
	if err != nil {
		return err
	}
	_, err = NewProjectActionSubmitter(store, executor).Inspect(ctx, r.action.ActionID)
	if err == nil {
		return ErrProjectActionSubmitUnknown
	}
	if !errors.Is(err, ErrProjectRecoveryNotFound) {
		return err
	}
	if err = r.checkTarget(ctx, s.taskPilot(ask.RootID, ask.TaskID)); err != nil {
		return err
	}
	if err = checkFrozenActionDependencies(ctx, store, executor, r.action, r.payload.DependsOn); err != nil {
		return err
	}
	if r.intent.PilotExpiresNS >= 0 {
		own := NewProjectOwnership(store, r.payload.Ref.NodeID, nil)
		version, err := own.ProjectDecisionVersion(ctx, r.payload.ProjectID)
		if err != nil {
			return err
		}
		if version != r.snap.ExpectedVersion && !own.OnlyApprovedTaskActions(ctx, r.payload.Ref, r.payload.OwnerID, r.payload.TaskID, r.snap.ExpectedVersion, version) {
			return ErrProjectDecisionVersionConflict
		}
	}
	return nil
}
