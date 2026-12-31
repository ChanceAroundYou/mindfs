package api

import (
	"context"
	"errors"
	"time"

	"mindfs/server/internal/mindfs"
)

// RecoverApprovedProjectActions resumes only approved project cards that pass
// the same original binding checks used by the claimed execution path.
func (h *HTTPHandler) RecoverApprovedProjectActions(ctx context.Context, l *mindfs.PendingAskApprovalLifecycle, user string) error {
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil || l == nil || user == "" {
		return nil
	}
	asks, err := l.ListTaskApprovals(ctx)
	if err != nil {
		return err
	}
	node := h.NodeID
	if node == "" {
		node = h.NodeName
	}
	var errs []error
	for _, a := range asks {
		unknown := a.Status == mindfs.PendingAskStatusExecutionUnknown && a.ActionKind != mindfs.PendingAskActionProjectStartWorkflow
		approved := a.Status == mindfs.PendingAskStatusApproved && a.ExpiresAt != nil && a.ExpiresAt.After(time.Now())
		if (!unknown && !approved) || !isProjectApproval(a.ActionKind) || a.UserID != user || !validProjectCard(a, node) {
			continue
		}
		store, err := h.AppContext.Kanban.TaskStoreForRoot(a.RootID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		intent, found, err := mindfs.NewProjectOwnership(store, node, nil).ProjectActionIntent(ctx, a.DecisionID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !found || !matchesProjectIntent(a, intent, node) {
			continue
		}
		if unknown {
			if err := h.AppContext.Kanban.ReconcileInterruptedProjectCloseout(ctx, a, user); err != nil && !errors.Is(err, mindfs.ErrProjectActionSubmitUnknown) {
				errs = append(errs, err)
			}
			continue
		}
		if err := h.AppContext.Kanban.ValidateApprovedProjectAction(ctx, a, user); err != nil {
			continue
		}
		if _, err := h.executePendingAction(ctx, l, a, user); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
