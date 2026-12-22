package kanban

import (
	"context"
	"strings"
)

// ClaimTaskApprovalExecution 为指定用户领取一次审批执行权。
// 空 claimToken 由 store 生成；重复领取和 execution_unknown 都由 store 拒绝。
func (l *PendingAskApprovalLifecycle) ClaimTaskApprovalExecution(
	ctx context.Context,
	id, userID, claimedBy, claimToken string,
) (PendingAsk, error) {
	ask, store, err := l.findTaskApproval(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	userID = strings.TrimSpace(userID)
	if userID == "" || (ask.UserID != "" && ask.UserID != userID) {
		return PendingAsk{}, ErrPendingAskUnauthorized
	}
	claimedBy = strings.TrimSpace(claimedBy)
	if claimedBy == "" {
		claimedBy = "approval_executor"
	}
	return store.ClaimApprovalExecution(ctx, id, PendingAskExecutionClaim{
		ActorRole:  PendingAskActorController,
		ClaimedBy:  claimedBy,
		ClaimToken: strings.TrimSpace(claimToken),
	})
}

// CompleteTaskApprovalExecution 把已领取审批的执行结果写回 pending_asks。
func (l *PendingAskApprovalLifecycle) CompleteTaskApprovalExecution(
	ctx context.Context,
	id string,
	in PendingAskExecutionCompletion,
) (PendingAsk, error) {
	_, store, err := l.findTaskApproval(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	return store.CompleteApprovalExecution(ctx, id, in)
}

// MarkTaskApprovalExecutionUnknown 把已领取但结果不明的审批标为 execution_unknown。
func (l *PendingAskApprovalLifecycle) MarkTaskApprovalExecutionUnknown(
	ctx context.Context,
	id string,
	in PendingAskExecutionUnknownInput,
) (PendingAsk, error) {
	_, store, err := l.findTaskApproval(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	return store.MarkApprovalExecutionUnknown(ctx, id, in)
}

// ListTaskApprovals 返回所有 root 中统一的审批类 pending_asks。
func (l *PendingAskApprovalLifecycle) ListTaskApprovals(ctx context.Context) ([]PendingAsk, error) {
	var asks []PendingAsk
	for _, rootID := range l.rootIDs() {
		store, err := l.storeForRoot(rootID)
		if err != nil {
			return nil, err
		}
		items, err := store.ListPendingAsks(ctx, PendingAskFilter{Kind: PendingAskKindApproval})
		if err != nil {
			return nil, err
		}
		asks = append(asks, items...)
	}
	return asks, nil
}

// MarkInterruptedTaskApprovalExecutionsUnknown 跨 root 把上次进程遗留的
// executing 审批收口为 execution_unknown；继续保留领取令牌与恢复依据。
func (l *PendingAskApprovalLifecycle) MarkInterruptedTaskApprovalExecutionsUnknown(
	ctx context.Context,
	reason string,
) (int, error) {
	var total int
	var firstErr error
	for _, rootID := range l.rootIDs() {
		store, err := l.storeForRoot(rootID)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		n, err := store.MarkInterruptedApprovalExecutionsUnknown(ctx, reason)
		total += n
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return total, firstErr
}
