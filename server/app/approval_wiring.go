package app

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"time"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api"
	"mindfs/server/internal/kanban"
)

// wireApprovalLedger 装配 M4 审批账本：打开 per-account SQLite，注入 AppContext
// （供浏览器端点与执行器用）、复用同一实例满足 kanban.ApprovalCreator（L3 卡创建），
// 并把同一实例交给 HTTP handler（含 nil 时的 501 语义）。
//
// 数据面 / 控制面两端口是同一 store 的两个适配面：agentgw 与 kanban 互不 import，
// 由这里做桥接。
func wireApprovalLedger(services *api.AppContext, handler *api.HTTPHandler) {
	if services == nil || handler == nil {
		return
	}
	dir := strings.TrimSpace(services.ConfigDir())
	if dir == "" {
		return
	}
	store, err := agentgw.OpenApprovalStore(filepath.Join(dir, "approvals"))
	if err != nil {
		log.Printf("[approvals] open.error account=%s err=%v", services.RuntimeUserID(), err)
		return
	}
	store.SetRouter(handler.AgentRouter)
	store.SetUserID(services.RuntimeUserID())
	if n, err := store.RecoverInterruptedExecutions(context.Background()); err != nil {
		log.Printf("[approvals] recover_interrupted.error account=%s err=%v", services.RuntimeUserID(), err)
	} else if n > 0 {
		log.Printf("[approvals] recover_interrupted account=%s count=%d result=unknown", services.RuntimeUserID(), n)
	}
	var pending *kanban.PendingAskApprovalLifecycle
	if services.Kanban != nil {
		pending = kanban.NewPendingAskApprovalLifecycle(services.Kanban, services.RuntimeUserID)
		if err := recoverPendingAskApprovalExecutions(context.Background(), store, pending); err != nil {
			log.Printf("[approvals] recover_pending_asks.error account=%s err=%v", services.RuntimeUserID(), err)
		}
	}
	handler.Approvals = store
	services.Approvals = store
	adapter := approvalCreatorAdapter{store: store, pending: pending}
	if pending != nil {
		services.Kanban.SetApprovalCreator(adapter)
	}
	// 审批类 pending_asks（workflow 发布固化 / human gate）必须有用户身份；
	// 生产用账户的 RuntimeUserID 作为归属者。
	services.Kanban.SetApprovalUserProvider(services.RuntimeUserID)
	handler.ApprovalCreator = adapter
}

// approvalCreatorAdapter 把 kanban 的 L3 卡创建端口适配到 agentgw.ApprovalStore，
// 有 Kanban 服务时同时把同一审批镜像进 root 维度的 pending_asks。
type approvalCreatorAdapter struct {
	store   *agentgw.ApprovalStore
	pending *kanban.PendingAskApprovalLifecycle
}

func (a approvalCreatorAdapter) CreateTaskApproval(ctx context.Context, in kanban.TaskApprovalRequest) (string, error) {
	existedBefore := false
	if decisionID := strings.TrimSpace(in.DecisionID); decisionID != "" && a.pending != nil {
		_, lookupErr := a.store.GetByDecisionID(ctx, decisionID)
		switch {
		case lookupErr == nil:
			existedBefore = true
		case !errors.Is(lookupErr, agentgw.ErrApprovalNotFound):
			return "", lookupErr
		}
	}
	created, err := a.store.Create(ctx, agentgw.ApprovalRequest{
		UserID:        in.UserID,
		OriginNode:    in.OriginNode,
		OriginRootID:  in.OriginRootID,
		OriginSession: in.OriginSession,
		OriginTaskID:  in.OriginTaskID,
		CallerRole:    in.CallerRole,
		CallerAgent:   in.CallerAgent,
		Reason:        in.Reason,
		TargetNode:    in.TargetNode,
		TargetRootID:  in.TargetRootID,
		ActionKind:    in.ActionKind,
		Summary:       in.Summary,
		Payload:       in.Payload,
		Precondition:  in.Precondition,
		DecisionID:    in.DecisionID,
	})
	if err != nil {
		return "", err
	}
	if a.pending != nil {
		var expiresAt *time.Time
		if !created.ExpiresAt.IsZero() {
			expiresAt = &created.ExpiresAt
		}
		if _, err := a.pending.CreateTaskApprovalWithID(ctx, kanban.TaskApprovalRequest{
			UserID:        created.UserID,
			OriginNode:    created.OriginNode,
			OriginRootID:  created.OriginRootID,
			OriginSession: created.OriginSession,
			OriginTaskID:  created.OriginTaskID,
			CallerRole:    created.CallerRole,
			CallerAgent:   created.CallerAgent,
			Reason:        created.Reason,
			TargetNode:    created.TargetNode,
			TargetRootID:  created.TargetRootID,
			ActionKind:    created.ActionKind,
			Summary:       created.Summary,
			Payload:       created.Payload,
			Precondition:  created.Precondition,
			DecisionID:    created.DecisionID,
		}, created.ID, expiresAt); err != nil {
			if !existedBefore {
				cleanupCtx := context.WithoutCancel(ctx)
				if delErr := a.store.DeletePendingApproval(cleanupCtx, created.UserID, created.ID); delErr != nil &&
					!errors.Is(delErr, agentgw.ErrApprovalNotFound) {
					log.Printf("[approvals] mirror_rollback.error id=%s err=%v", created.ID, delErr)
				}
			}
			if errors.Is(err, kanban.ErrPendingAskDecisionConflict) {
				return "", agentgw.ErrApprovalDecisionConflict
			}
			return "", err
		}
	}
	return created.ID, nil
}
