package kanban

import (
	"context"
	"fmt"
	"strings"
)

func (s *PendingAskStore) loadApprovalAsk(ctx context.Context, id string) (PendingAsk, error) {
	ask, err := s.GetPendingAsk(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	if ask.Kind != PendingAskKindApproval {
		return PendingAsk{}, ErrPendingAskKindMismatch
	}
	return ask, nil
}

func pendingAskApprovalActorAllowed(role PendingAskActorRole) bool {
	return role == PendingAskActorUser || role == PendingAskActorController
}

// DecideApproval 以 CAS 记录用户/控制面对审批的决定。
// 只有 pending 可决定；已领取执行的审批不能再被决定或撤销。
func (s *PendingAskStore) DecideApproval(ctx context.Context, id string, in PendingAskDecisionInput) (PendingAsk, error) {
	if err := s.ready(); err != nil {
		return PendingAsk{}, err
	}
	if in.Decision != PendingAskDecisionApprove && in.Decision != PendingAskDecisionReject {
		return PendingAsk{}, fmt.Errorf("%w: invalid approval decision %q", ErrPendingAskInvalid, in.Decision)
	}
	ask, err := s.loadApprovalAsk(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	if !pendingAskApprovalActorAllowed(in.ActorRole) {
		return PendingAsk{}, ErrPendingAskUnauthorized
	}
	actorUserID := strings.TrimSpace(in.ActorUserID)
	if actorUserID != "" && ask.UserID != "" && actorUserID != ask.UserID {
		return PendingAsk{}, ErrPendingAskUnauthorized
	}
	if ask.Status != PendingAskStatusPending {
		return PendingAsk{}, ErrPendingAskNotOpen
	}
	now := s.clock()
	if pendingAskExpired(ask, now) {
		_, markErr := s.markPendingAskExpired(ctx, ask.ID, now)
		if markErr != nil {
			return PendingAsk{}, markErr
		}
		return PendingAsk{}, ErrPendingAskExpired
	}
	decidedUserID := actorUserID
	if decidedUserID == "" {
		decidedUserID = ask.UserID
	}
	status := PendingAskStatusApproved
	endReason := ""
	endedBy := ""
	endedAt := ""
	if in.Decision == PendingAskDecisionReject {
		status = PendingAskStatusRejected
		endReason = "rejected"
		endedBy = string(in.ActorRole)
		endedAt = formatPendingAskTime(now)
	}
	nowText := formatPendingAskTime(now)
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_asks
SET status = ?, decided_by = ?, decided_user_id = ?, decision_note = ?, decided_at = ?,
    end_reason = ?, ended_by = ?, ended_at = ?, updated_at = ?
WHERE id = ? AND status = 'pending'`,
		string(status), string(in.ActorRole), decidedUserID, strings.TrimSpace(in.Note), nowText,
		endReason, endedBy, endedAt, nowText, ask.ID)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("decide approval: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return PendingAsk{}, fmt.Errorf("decide approval rows: %w", err)
	}
	current, err := s.GetPendingAsk(ctx, ask.ID)
	if err != nil {
		return PendingAsk{}, err
	}
	if affected == 0 {
		if current.Status == PendingAskStatusExpired {
			return PendingAsk{}, ErrPendingAskExpired
		}
		return PendingAsk{}, ErrPendingAskNotOpen
	}
	return current, nil
}

func (s *PendingAskStore) claimApprovalFailure(ctx context.Context, id string) error {
	current, err := s.GetPendingAsk(ctx, id)
	if err != nil {
		return err
	}
	switch current.Status {
	case PendingAskStatusExpired:
		return ErrPendingAskExpired
	case PendingAskStatusExecuting:
		return ErrPendingAskAlreadyClaimed
	case PendingAskStatusExecutionUnknown:
		return ErrPendingAskExecutionUnknown
	default:
		return ErrPendingAskNotOpen
	}
}

// ClaimApprovalExecution 用 CAS 把 approved 领取为 executing，并写入执行令牌。
// 只有一个执行者能领取；execution_unknown 永不允许重新领取。
func (s *PendingAskStore) ClaimApprovalExecution(ctx context.Context, id string, in PendingAskExecutionClaim) (PendingAsk, error) {
	if err := s.ready(); err != nil {
		return PendingAsk{}, err
	}
	ask, err := s.loadApprovalAsk(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	if !pendingAskApprovalActorAllowed(in.ActorRole) {
		return PendingAsk{}, ErrPendingAskUnauthorized
	}
	switch ask.Status {
	case PendingAskStatusExecuting:
		return PendingAsk{}, ErrPendingAskAlreadyClaimed
	case PendingAskStatusExecutionUnknown:
		return PendingAsk{}, ErrPendingAskExecutionUnknown
	case PendingAskStatusApproved:
	default:
		return PendingAsk{}, ErrPendingAskNotOpen
	}
	now := s.clock()
	if pendingAskExpired(ask, now) {
		_, markErr := s.markPendingAskExpired(ctx, ask.ID, now)
		if markErr != nil {
			return PendingAsk{}, markErr
		}
		return PendingAsk{}, ErrPendingAskExpired
	}
	token := strings.TrimSpace(in.ClaimToken)
	if token == "" {
		token = newID("exec")
	}
	nowText := formatPendingAskTime(now)
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_asks
SET status = 'executing', execution_claim_token = ?, execution_claimed_by = ?,
    execution_claimed_at = ?, updated_at = ?
WHERE id = ? AND status = 'approved'`,
		token, strings.TrimSpace(in.ClaimedBy), nowText, nowText, ask.ID)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("claim approval execution: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return PendingAsk{}, fmt.Errorf("claim approval execution rows: %w", err)
	}
	if affected == 0 {
		return PendingAsk{}, s.claimApprovalFailure(ctx, ask.ID)
	}
	return s.GetPendingAsk(ctx, ask.ID)
}

func (s *PendingAskStore) completeApprovalFailure(ctx context.Context, id string) error {
	current, err := s.GetPendingAsk(ctx, id)
	if err != nil {
		return err
	}
	if current.Status == PendingAskStatusExecutionUnknown {
		return ErrPendingAskExecutionUnknown
	}
	return ErrPendingAskNotOpen
}

// CompleteApprovalExecution 仅接受持有当前执行令牌的 executing 行，并把它
// 收敛为 executed 或 failed。未知状态保留证据，不能通过完成调用重放。
func (s *PendingAskStore) CompleteApprovalExecution(ctx context.Context, id string, in PendingAskExecutionCompletion) (PendingAsk, error) {
	if err := s.ready(); err != nil {
		return PendingAsk{}, err
	}
	ask, err := s.loadApprovalAsk(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	switch ask.Status {
	case PendingAskStatusExecutionUnknown:
		return PendingAsk{}, ErrPendingAskExecutionUnknown
	case PendingAskStatusExecuting:
	default:
		return PendingAsk{}, ErrPendingAskNotOpen
	}
	token := strings.TrimSpace(in.ClaimToken)
	if token == "" || ask.ExecutionClaimToken == "" || token != ask.ExecutionClaimToken {
		return PendingAsk{}, ErrPendingAskClaimMismatch
	}
	result := in.Result
	if result == nil {
		result = map[string]any{}
	}
	resultJSON, err := marshalPendingAskObject(result)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("%w: marshal execution result: %v", ErrPendingAskInvalid, err)
	}
	status := PendingAskStatusFailed
	executionError := strings.TrimSpace(in.Error)
	if in.Succeeded {
		status = PendingAskStatusExecuted
		executionError = ""
	}
	nowText := formatPendingAskTime(s.clock())
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_asks
SET status = ?, execution_result_json = ?, execution_error = ?, executed_at = ?,
    end_reason = ?, ended_at = ?, updated_at = ?
WHERE id = ? AND status = 'executing' AND execution_claim_token = ?`,
		string(status), resultJSON, executionError, nowText,
		string(status), nowText, nowText, ask.ID, ask.ExecutionClaimToken)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("complete approval execution: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return PendingAsk{}, fmt.Errorf("complete approval execution rows: %w", err)
	}
	if affected == 0 {
		return PendingAsk{}, s.completeApprovalFailure(ctx, ask.ID)
	}
	return s.GetPendingAsk(ctx, ask.ID)
}

// MarkApprovalExecutionUnknown 把已领取但结果不明的执行标为 execution_unknown。
// 该状态保留原执行令牌与领取信息，重复标记是幂等的且不覆盖首次原因。
func (s *PendingAskStore) MarkApprovalExecutionUnknown(ctx context.Context, id string, in PendingAskExecutionUnknownInput) (PendingAsk, error) {
	if err := s.ready(); err != nil {
		return PendingAsk{}, err
	}
	ask, err := s.loadApprovalAsk(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	token := strings.TrimSpace(in.ClaimToken)
	switch ask.Status {
	case PendingAskStatusExecutionUnknown:
		if token == "" || ask.ExecutionClaimToken == "" || token != ask.ExecutionClaimToken {
			return PendingAsk{}, ErrPendingAskClaimMismatch
		}
		return ask, nil
	case PendingAskStatusExecuting:
	default:
		return PendingAsk{}, ErrPendingAskNotOpen
	}
	if token == "" || ask.ExecutionClaimToken == "" || token != ask.ExecutionClaimToken {
		return PendingAsk{}, ErrPendingAskClaimMismatch
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		reason = "execution_unknown"
	}
	nowText := formatPendingAskTime(s.clock())
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_asks
SET status = 'execution_unknown', execution_unknown_at = ?, execution_unknown_reason = ?,
    updated_at = ?
WHERE id = ? AND status = 'executing' AND execution_claim_token = ?`,
		nowText, reason, nowText, ask.ID, ask.ExecutionClaimToken)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("mark approval execution unknown: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return PendingAsk{}, fmt.Errorf("mark approval execution unknown rows: %w", err)
	}
	current, err := s.GetPendingAsk(ctx, ask.ID)
	if err != nil {
		return PendingAsk{}, err
	}
	if affected == 0 {
		if current.Status == PendingAskStatusExecutionUnknown {
			return current, nil
		}
		return PendingAsk{}, ErrPendingAskNotOpen
	}
	return current, nil
}

// MarkInterruptedApprovalExecutionsUnknown 是启动恢复清扫：所有遗留 executing
// 行转为 execution_unknown，不重放、不删除证据。
func (s *PendingAskStore) MarkInterruptedApprovalExecutionsUnknown(ctx context.Context, reason string) (int, error) {
	if err := s.ready(); err != nil {
		return 0, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "execution_interrupted"
	}
	nowText := formatPendingAskTime(s.clock())
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_asks
SET status = 'execution_unknown', execution_unknown_at = ?, execution_unknown_reason = ?,
    updated_at = ?
WHERE status = 'executing'`,
		nowText, reason, nowText)
	if err != nil {
		return 0, fmt.Errorf("mark interrupted approval executions unknown: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("mark interrupted approval executions unknown rows: %w", err)
	}
	return int(affected), nil
}

// AcknowledgeApprovalResultDelivered 确认执行结果已可靠反馈给归属请求方。
// 令牌不匹配、执行未知或尚未完成时拒绝确认；重复确认保持幂等。
func (s *PendingAskStore) AcknowledgeApprovalResultDelivered(ctx context.Context, id string, in PendingAskResultDeliveryAck) (PendingAsk, error) {
	if err := s.ready(); err != nil {
		return PendingAsk{}, err
	}
	ask, err := s.loadApprovalAsk(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	switch ask.Status {
	case PendingAskStatusExecutionUnknown:
		return PendingAsk{}, ErrPendingAskExecutionUnknown
	case PendingAskStatusExecuted, PendingAskStatusFailed:
	default:
		return PendingAsk{}, ErrPendingAskNotOpen
	}
	token := strings.TrimSpace(in.ExecutionClaimToken)
	if token == "" || ask.ExecutionClaimToken == "" || token != ask.ExecutionClaimToken {
		return PendingAsk{}, ErrPendingAskClaimMismatch
	}
	if ask.ExecutionResultDeliveredAt != nil {
		return ask, nil
	}
	nowText := formatPendingAskTime(s.clock())
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_asks
SET execution_result_delivered_at = ?, updated_at = ?
WHERE id = ? AND status IN ('executed', 'failed')
  AND execution_claim_token = ? AND execution_result_delivered_at = ''`,
		nowText, nowText, ask.ID, ask.ExecutionClaimToken)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("ack approval result delivered: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return PendingAsk{}, fmt.Errorf("ack approval result delivered rows: %w", err)
	}
	current, err := s.GetPendingAsk(ctx, ask.ID)
	if err != nil {
		return PendingAsk{}, err
	}
	if affected == 0 {
		if current.ExecutionResultDeliveredAt != nil {
			return current, nil
		}
		return PendingAsk{}, ErrPendingAskNotOpen
	}
	return current, nil
}
