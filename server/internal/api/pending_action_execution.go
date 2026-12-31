package api

import (
	"context"
	"errors"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/mindfs"
	"time"
)

func (h *HTTPHandler) executePendingAction(ctx context.Context, l pendingExecutionStore, ask mindfs.PendingAsk, user string) (mindfs.PendingAsk, error) {
	a, err := l.ClaimTaskApprovalExecution(ctx, ask.ID, user, "pending_ask_answer", "")
	if err != nil {
		return a, err
	}
	var result map[string]any
	var dispatchErr error
	project := isProjectApproval(a.ActionKind) || isProjectApproval(ask.ActionKind)
	if project {
		result, dispatchErr = h.resumeProjectApproval(ctx, ask, a, user)
	} else {
		result, dispatchErr = h.dispatchGatewayApproval(ctx, a)
	}
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if errors.Is(dispatchErr, agentgw.ErrDispatchUnknown) || errors.Is(dispatchErr, mindfs.ErrProjectActionSubmitUnknown) {
		unknown, err := l.MarkTaskApprovalExecutionUnknown(finish, a.ID, mindfs.PendingAskExecutionUnknownInput{ClaimToken: a.ExecutionClaimToken, Reason: dispatchErr.Error()})
		if err != nil {
			return unknown, err
		}
		return h.reconcileProjectWrite(finish, unknown, user)
	}
	completion := mindfs.PendingAskExecutionCompletion{ClaimToken: a.ExecutionClaimToken, Succeeded: dispatchErr == nil, Result: result}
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
	unknown, markErr := l.MarkTaskApprovalExecutionUnknown(fallback, a.ID, mindfs.PendingAskExecutionUnknownInput{
		ClaimToken: a.ExecutionClaimToken, Reason: "审批执行结果未能确认，请核实目标状态",
	})
	if markErr != nil {
		return unknown, errors.Join(err, markErr)
	}
	return h.reconcileProjectWrite(fallback, unknown, user)
}

// Manual approval and the owner policy share the original receipt check.
// Reconciliation never repeats the operation or infers a result from task status.
func (h *HTTPHandler) reconcileProjectWrite(ctx context.Context, a mindfs.PendingAsk, user string) (mindfs.PendingAsk, error) {
	if (a.ActionKind != "project.control_run" && a.ActionKind != "project.control_node" && a.ActionKind != "project.request_repair") || h.AppContext == nil || h.AppContext.Kanban == nil {
		return a, nil
	}
	svc := h.AppContext.Kanban
	if svc.ApprovalUser() != user || user == "" {
		return a, nil // retain the original unknown claim without a live matching owner
	}
	if err := svc.ReconcileInterruptedProjectCloseout(ctx, a, user); err != nil {
		if errors.Is(err, mindfs.ErrProjectActionSubmitUnknown) {
			return a, nil
		}
		return a, err
	}
	return mindfs.NewPendingAskApprovalLifecycle(svc, func() string { return user }).GetTaskApproval(ctx, a.ID)
}

type pendingExecutionStore interface {
	ClaimTaskApprovalExecution(context.Context, string, string, string, string) (mindfs.PendingAsk, error)
	CompleteTaskApprovalExecution(context.Context, string, mindfs.PendingAskExecutionCompletion) (mindfs.PendingAsk, error)
	MarkTaskApprovalExecutionUnknown(context.Context, string, mindfs.PendingAskExecutionUnknownInput) (mindfs.PendingAsk, error)
}

func (h *HTTPHandler) dispatchGatewayApproval(ctx context.Context, a mindfs.PendingAsk) (map[string]any, error) {
	node, _ := a.ActionTarget["node_id"].(string)
	root, _ := a.ActionTarget["root_id"].(string)
	action := agentgw.Approval{ID: a.ID, UserID: a.UserID, OriginNode: a.OriginNode, OriginRootID: a.RootID, OriginSession: a.SessionKey, OriginTaskID: a.TaskID, TargetNode: node, TargetRootID: root, ActionKind: a.ActionKind, Payload: a.ActionPayload, Precondition: a.ActionPrecondition}
	status, dispatchErr := h.AgentRouter.DispatchClaimedApproval(ctx, action, a.ExpiresAt)
	return map[string]any{"status": status}, dispatchErr
}
