package app

import (
	"context"
	"log"
	"path/filepath"
	"strings"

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
	handler.Approvals = store
	services.Approvals = store
	handler.ApprovalCreator = approvalCreatorAdapter{store: store}
	if services.Kanban != nil {
		services.Kanban.SetApprovalCreator(approvalCreatorAdapter{store: store})
	}
}

// approvalCreatorAdapter 把 kanban 的 L3 卡创建端口适配到 agentgw.ApprovalStore。
type approvalCreatorAdapter struct {
	store *agentgw.ApprovalStore
}

func (a approvalCreatorAdapter) CreateTaskApproval(ctx context.Context, in kanban.TaskApprovalRequest) (string, error) {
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
	return created.ID, nil
}
