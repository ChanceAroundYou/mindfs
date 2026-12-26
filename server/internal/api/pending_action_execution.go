package api

import (
	"context"
	"errors"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
	"time"
)

func (h *HTTPHandler) executePendingAction(ctx context.Context, l pendingExecutionStore, ask kanban.PendingAsk, user string) (kanban.PendingAsk, error) {
	a, err := l.ClaimTaskApprovalExecution(ctx, ask.ID, user, "pending_ask_answer", "")
	if err != nil {
		return a, err
	}
	var result map[string]any
	var dispatchErr error
	project := a.ActionKind == projectStartApproval || ask.ActionKind == projectStartApproval
	if project {
		result, dispatchErr = h.resumeProjectApproval(ctx, ask, a, user)
	} else {
		result, dispatchErr = h.dispatchGatewayApproval(ctx, a)
	}
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if errors.Is(dispatchErr, agentgw.ErrDispatchUnknown) || errors.Is(dispatchErr, kanban.ErrProjectActionSubmitUnknown) {
		return l.MarkTaskApprovalExecutionUnknown(finish, a.ID, kanban.PendingAskExecutionUnknownInput{ClaimToken: a.ExecutionClaimToken, Reason: dispatchErr.Error()})
	}
	completion := kanban.PendingAskExecutionCompletion{ClaimToken: a.ExecutionClaimToken, Succeeded: dispatchErr == nil, Result: result}
	if dispatchErr != nil {
		completion.Error = dispatchErr.Error()
	}
	final, err := l.CompleteTaskApprovalExecution(finish, a.ID, completion)
	if err == nil {
		if errors.Is(dispatchErr, errProjectResumeUnavailable) || errors.Is(dispatchErr, errProjectApprovalMismatch) {
			return final, dispatchErr
		}
		return final, nil
	}
	// A completion timeout may follow a successful dispatch. Keep the original
	// claim so an already committed result cannot be overwritten.
	fallback, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	unknown, markErr := l.MarkTaskApprovalExecutionUnknown(fallback, a.ID, kanban.PendingAskExecutionUnknownInput{
		ClaimToken: a.ExecutionClaimToken, Reason: "审批执行结果未能确认，请核实目标状态",
	})
	if markErr != nil {
		return unknown, errors.Join(err, markErr)
	}
	return unknown, nil
}

type pendingExecutionStore interface {
	ClaimTaskApprovalExecution(context.Context, string, string, string, string) (kanban.PendingAsk, error)
	CompleteTaskApprovalExecution(context.Context, string, kanban.PendingAskExecutionCompletion) (kanban.PendingAsk, error)
	MarkTaskApprovalExecutionUnknown(context.Context, string, kanban.PendingAskExecutionUnknownInput) (kanban.PendingAsk, error)
}

func (h *HTTPHandler) dispatchGatewayApproval(ctx context.Context, a kanban.PendingAsk) (map[string]any, error) {
	node, _ := a.ActionTarget["node_id"].(string)
	root, _ := a.ActionTarget["root_id"].(string)
	action := agentgw.Approval{ID: a.ID, UserID: a.UserID, OriginNode: a.OriginNode, OriginRootID: a.RootID, OriginSession: a.SessionKey, OriginTaskID: a.TaskID, TargetNode: node, TargetRootID: root, ActionKind: a.ActionKind, Payload: a.ActionPayload, Precondition: a.ActionPrecondition}
	status, dispatchErr := h.AgentRouter.DispatchClaimedApproval(ctx, action, a.ExpiresAt)
	return map[string]any{"status": status}, dispatchErr
}
