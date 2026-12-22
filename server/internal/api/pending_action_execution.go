package api

import (
	"context"
	"errors"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
	"time"
)

func (h *HTTPHandler) executePendingAction(ctx context.Context, l *kanban.PendingAskApprovalLifecycle, ask kanban.PendingAsk, user string) (kanban.PendingAsk, error) {
	a, err := l.ClaimTaskApprovalExecution(ctx, ask.ID, user, "pending_ask_answer", "")
	if err != nil {
		return a, err
	}
	node, _ := a.ActionTarget["node_id"].(string)
	root, _ := a.ActionTarget["root_id"].(string)
	action := agentgw.Approval{ID: a.ID, UserID: a.UserID, OriginNode: a.OriginNode, OriginRootID: a.RootID, OriginSession: a.SessionKey, OriginTaskID: a.TaskID, TargetNode: node, TargetRootID: root, ActionKind: a.ActionKind, Payload: a.ActionPayload, Precondition: a.ActionPrecondition}
	status, dispatchErr := h.AgentRouter.DispatchClaimedApproval(ctx, action, a.ExpiresAt)
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if errors.Is(dispatchErr, agentgw.ErrDispatchUnknown) {
		return l.MarkTaskApprovalExecutionUnknown(finish, a.ID, kanban.PendingAskExecutionUnknownInput{ClaimToken: a.ExecutionClaimToken, Reason: dispatchErr.Error()})
	}
	result := kanban.PendingAskExecutionCompletion{ClaimToken: a.ExecutionClaimToken, Succeeded: dispatchErr == nil, Result: map[string]any{"status": status}}
	if dispatchErr != nil {
		result.Error = dispatchErr.Error()
	}
	return l.CompleteTaskApprovalExecution(finish, a.ID, result)
}
