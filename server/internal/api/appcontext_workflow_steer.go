package api

import (
	"context"
	"strings"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/kanban"
)

// SteerWorkflowComment 是看板「留言中途注入」端口（批次 4 / D4）。
//
// 池内 key 是 `<agent>-<sessionKey>`；agent 取节点行冻结的选择。能力缺失时回
// rejected，让看板退回节点收尾的 FIFO，而不是丢留言。
func (s *AppContext) SteerWorkflowComment(ctx context.Context, in kanban.WorkflowCommentSteerInput) (kanban.WorkflowCommentSteerReceipt, error) {
	pool := s.GetAgentPool()
	sessionKey := strings.TrimSpace(in.SessionKey)
	if pool == nil || sessionKey == "" {
		return kanban.WorkflowSteerRejected, nil
	}
	agentName := ""
	if store, err := s.Kanban.TaskStoreForRoot(in.RootID); err == nil {
		if nr, err := store.WorkflowNodeRunByID(ctx, in.NodeRunID); err == nil {
			agentName = nr.Agent
		}
	}
	key := wsAgentPoolSessionKey(sessionKey, agentName)
	if !pool.SupportsSteer(key) {
		return kanban.WorkflowSteerRejected, nil
	}
	receipt, err := pool.Steer(ctx, key, in.Body)
	if err != nil {
		return kanban.WorkflowSteerUnknown, err
	}
	switch receipt {
	case agenttypes.SteerReceiptConfirmed:
		return kanban.WorkflowSteerConfirmed, nil
	case agenttypes.SteerReceiptSent:
		return kanban.WorkflowSteerSent, nil
	case agenttypes.SteerReceiptRejected:
		return kanban.WorkflowSteerRejected, nil
	default:
		return kanban.WorkflowSteerUnknown, nil
	}
}
