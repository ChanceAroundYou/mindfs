package app

import (
	"context"
	"errors"
	"log"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api"
	"mindfs/server/internal/kanban"
)

func wireApprovalLedger(services *api.AppContext, handler *api.HTTPHandler) {
	if services == nil || services.Kanban == nil || handler == nil {
		return
	}
	pending := kanban.NewPendingAskApprovalLifecycle(services.Kanban, services.RuntimeUserID)
	if err := recoverPendingAskApprovalExecutions(context.Background(), pending); err != nil {
		log.Printf("[approvals] recover.error err=%v", err)
		return
	}
	adapter := approvalCreatorAdapter{pending: pending, app: services}
	services.Kanban.SetApprovalCreator(adapter)
	services.Kanban.SetApprovalUserProvider(services.RuntimeUserID)
	handler.ApprovalCreator = adapter
	if err := handler.RecoverApprovedProjectActions(context.Background(), pending, services.RuntimeUserID()); err != nil {
		log.Printf("[approvals] recover.project.error err=%v", err)
	}
}

type approvalCreatorAdapter struct {
	pending *kanban.PendingAskApprovalLifecycle
	app     *api.AppContext
}

func (a approvalCreatorAdapter) CreateTaskApproval(ctx context.Context, in kanban.TaskApprovalRequest) (string, error) {
	owner := a.app.RuntimeUserID()
	if owner == "" || (in.UserID != "" && in.UserID != owner) {
		return "", kanban.ErrPendingAskUnauthorized
	}
	in.UserID = owner
	ask, created, err := a.pending.CreateOrReplayTaskApproval(ctx, in)
	if errors.Is(err, kanban.ErrPendingAskDecisionConflict) {
		return "", agentgw.ErrApprovalDecisionConflict
	}
	if err != nil {
		return "", err
	}
	if created && ask.Status == kanban.PendingAskStatusPending {
		if err := a.app.NotifyPendingApprovalCreated(ctx, ask); err != nil {
			log.Printf("[approvals] notice.error id=%s err=%v", ask.ID, err)
		}
	}
	return ask.ID, nil
}
