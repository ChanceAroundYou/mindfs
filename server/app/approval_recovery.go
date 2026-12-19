package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
)

// recoverPendingAskApprovalExecutions 在审批账本接线后对齐 legacy 账本与
// pending_asks：已领取但结果不明的执行绝不重放，已落定的 legacy 结果回填
// pending ask，未知 pending ask 会关闭 legacy 侧仍可执行的状态。
func recoverPendingAskApprovalExecutions(
	ctx context.Context,
	store *agentgw.ApprovalStore,
	lifecycle *kanban.PendingAskApprovalLifecycle,
) error {
	if store == nil || lifecycle == nil {
		return nil
	}
	asks, err := lifecycle.ListTaskApprovals(ctx)
	if err != nil {
		return err
	}
	var firstErr error
	record := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, ask := range asks {
		switch ask.Status {
		case kanban.PendingAskStatusExecuting:
			record(reconcileExecutingApprovalAsk(ctx, store, lifecycle, ask))
		case kanban.PendingAskStatusApproved:
			record(reconcileApprovedApprovalAsk(ctx, store, lifecycle, ask))
		case kanban.PendingAskStatusExecutionUnknown:
			record(closeLegacyBehindUnknownPendingAsk(ctx, store, ask))
		}
	}
	if _, err := lifecycle.MarkInterruptedTaskApprovalExecutionsUnknown(ctx, "server_restarted"); err != nil {
		record(err)
	}
	return firstErr
}

func reconcileExecutingApprovalAsk(
	ctx context.Context,
	store *agentgw.ApprovalStore,
	lifecycle *kanban.PendingAskApprovalLifecycle,
	ask kanban.PendingAsk,
) error {
	approval, err := store.Get(ctx, ask.UserID, ask.ID)
	if errors.Is(err, agentgw.ErrApprovalNotFound) {
		return markPendingApprovalUnknown(ctx, lifecycle, ask.ID, ask.ExecutionClaimToken, "legacy_approval_missing")
	}
	if err != nil {
		return err
	}
	switch approval.Status {
	case agentgw.ApprovalExecuted:
		return completePendingApprovalSuccess(ctx, lifecycle, ask.ID, ask.ExecutionClaimToken, approval)
	case agentgw.ApprovalFailed:
		if agentgw.ApprovalExecutionInterrupted(approval) {
			return markPendingApprovalUnknown(ctx, lifecycle, ask.ID, ask.ExecutionClaimToken, approval.ExecutionError)
		}
		return completePendingApprovalFailure(ctx, lifecycle, ask.ID, ask.ExecutionClaimToken, approval)
	case agentgw.ApprovalPending, agentgw.ApprovalApproved, agentgw.ApprovalExecuting:
		if _, err := store.MarkExecutionUnknown(ctx, approval.UserID, approval.ID, "pending_ask_execution_interrupted"); err != nil &&
			!errors.Is(err, agentgw.ErrApprovalNotFound) {
			return err
		}
		return markPendingApprovalUnknown(ctx, lifecycle, ask.ID, ask.ExecutionClaimToken, "server_restarted")
	default:
		return completePendingApprovalFailure(ctx, lifecycle, ask.ID, ask.ExecutionClaimToken, approval)
	}
}

func reconcileApprovedApprovalAsk(
	ctx context.Context,
	store *agentgw.ApprovalStore,
	lifecycle *kanban.PendingAskApprovalLifecycle,
	ask kanban.PendingAsk,
) error {
	approval, err := store.Get(ctx, ask.UserID, ask.ID)
	if errors.Is(err, agentgw.ErrApprovalNotFound) {
		claimed, claimErr := lifecycle.ClaimTaskApprovalExecution(ctx, ask.ID, ask.UserID, "recovery", "")
		if claimErr != nil {
			return claimErr
		}
		return completePendingApprovalFailure(ctx, lifecycle, ask.ID, claimed.ExecutionClaimToken, agentgw.Approval{
			Status:         agentgw.ApprovalFailed,
			ExecutionError: "legacy approval not found",
		})
	}
	if err != nil {
		return err
	}
	switch approval.Status {
	case agentgw.ApprovalPending, agentgw.ApprovalApproved:
		return nil
	case agentgw.ApprovalExecuted:
		claimed, err := lifecycle.ClaimTaskApprovalExecution(ctx, ask.ID, ask.UserID, "recovery", "")
		if err != nil {
			return err
		}
		return completePendingApprovalSuccess(ctx, lifecycle, ask.ID, claimed.ExecutionClaimToken, approval)
	case agentgw.ApprovalFailed:
		claimed, err := lifecycle.ClaimTaskApprovalExecution(ctx, ask.ID, ask.UserID, "recovery", "")
		if err != nil {
			return err
		}
		if agentgw.ApprovalExecutionInterrupted(approval) {
			return markPendingApprovalUnknown(ctx, lifecycle, ask.ID, claimed.ExecutionClaimToken, approval.ExecutionError)
		}
		return completePendingApprovalFailure(ctx, lifecycle, ask.ID, claimed.ExecutionClaimToken, approval)
	case agentgw.ApprovalExecuting:
		closed, markErr := store.MarkExecutionUnknown(ctx, approval.UserID, approval.ID, "pending_ask_recovery")
		if markErr != nil && !errors.Is(markErr, agentgw.ErrApprovalNotFound) {
			return markErr
		}
		if closed.ExecutionError != "" {
			approval = closed
		}
		claimed, claimErr := lifecycle.ClaimTaskApprovalExecution(ctx, ask.ID, ask.UserID, "recovery", "")
		if claimErr != nil {
			return claimErr
		}
		reason := approval.ExecutionError
		if reason == "" {
			reason = "server_restarted"
		}
		return markPendingApprovalUnknown(ctx, lifecycle, ask.ID, claimed.ExecutionClaimToken, reason)
	default:
		claimed, err := lifecycle.ClaimTaskApprovalExecution(ctx, ask.ID, ask.UserID, "recovery", "")
		if err != nil {
			return err
		}
		return completePendingApprovalFailure(ctx, lifecycle, ask.ID, claimed.ExecutionClaimToken, approval)
	}
}

func closeLegacyBehindUnknownPendingAsk(
	ctx context.Context,
	store *agentgw.ApprovalStore,
	ask kanban.PendingAsk,
) error {
	approval, err := store.Get(ctx, ask.UserID, ask.ID)
	if errors.Is(err, agentgw.ErrApprovalNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	switch approval.Status {
	case agentgw.ApprovalPending, agentgw.ApprovalApproved, agentgw.ApprovalExecuting:
		_, err := store.MarkExecutionUnknown(ctx, approval.UserID, approval.ID, "pending_ask_execution_unknown")
		return err
	default:
		return nil
	}
}

func completePendingApprovalSuccess(
	ctx context.Context,
	lifecycle *kanban.PendingAskApprovalLifecycle,
	id, claimToken string,
	approval agentgw.Approval,
) error {
	_, err := lifecycle.CompleteTaskApprovalExecution(ctx, id, kanban.PendingAskExecutionCompletion{
		ClaimToken: claimToken,
		Succeeded:  true,
		Result:     pendingApprovalResult(approval),
	})
	return err
}

func completePendingApprovalFailure(
	ctx context.Context,
	lifecycle *kanban.PendingAskApprovalLifecycle,
	id, claimToken string,
	approval agentgw.Approval,
) error {
	message := approval.ExecutionError
	if message == "" {
		message = fmt.Sprintf("approval %s", approval.Status)
	}
	_, err := lifecycle.CompleteTaskApprovalExecution(ctx, id, kanban.PendingAskExecutionCompletion{
		ClaimToken: claimToken,
		Succeeded:  false,
		Result:     pendingApprovalResult(approval),
		Error:      message,
	})
	return err
}

func markPendingApprovalUnknown(
	ctx context.Context,
	lifecycle *kanban.PendingAskApprovalLifecycle,
	id, claimToken, reason string,
) error {
	_, err := lifecycle.MarkTaskApprovalExecutionUnknown(ctx, id, kanban.PendingAskExecutionUnknownInput{
		ClaimToken: claimToken,
		Reason:     reason,
	})
	return err
}

func pendingApprovalResult(approval agentgw.Approval) map[string]any {
	result := map[string]any{
		"ok":               approval.Status == agentgw.ApprovalExecuted,
		"approval_status":  string(approval.Status),
		"execution_status": approval.ExecutionStatus,
	}
	if approval.ExecutionError != "" {
		result["error"] = approval.ExecutionError
	}
	if approval.ExecutedAt != nil && !approval.ExecutedAt.IsZero() {
		result["executed_at"] = approval.ExecutedAt.UTC().Format(time.RFC3339Nano)
	}
	return result
}
