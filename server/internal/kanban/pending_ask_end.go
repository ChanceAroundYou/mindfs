package kanban

import (
	"context"
	"fmt"
	"strings"
	"time"
)

func pendingAskEndStatus(outcome PendingAskEndOutcome) (PendingAskStatus, bool) {
	switch outcome {
	case PendingAskEndCancelled:
		return PendingAskStatusCancelled, true
	case PendingAskEndExpired:
		return PendingAskStatusExpired, true
	case PendingAskEndInvalidated:
		return PendingAskStatusInvalidated, true
	default:
		return "", false
	}
}

func validatePendingAskEnd(in PendingAskEnd) (PendingAskStatus, error) {
	status, ok := pendingAskEndStatus(in.Outcome)
	if !ok {
		return "", fmt.Errorf("%w: invalid end outcome %q", ErrPendingAskInvalid, in.Outcome)
	}
	if in.ActorRole != "" && !validPendingAskActorRole(in.ActorRole) {
		return "", fmt.Errorf("%w: invalid actor role %q", ErrPendingAskInvalid, in.ActorRole)
	}
	return status, nil
}

func pendingAskEndReason(in PendingAskEnd) string {
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		reason = string(in.Outcome)
	}
	return reason
}

func pendingAskTerminalStatus(status PendingAskStatus) bool {
	switch status {
	case PendingAskStatusDelivered, PendingAskStatusExecuted, PendingAskStatusRejected,
		PendingAskStatusFailed, PendingAskStatusCancelled, PendingAskStatusExpired,
		PendingAskStatusInvalidated:
		return true
	default:
		return false
	}
}

func pendingAskClosableStatus(status PendingAskStatus) bool {
	switch status {
	case PendingAskStatusPending, PendingAskStatusAnswering, PendingAskStatusApproved:
		return true
	default:
		return false
	}
}

// EndPendingAsk 结束单个仍可撤销的 Ask。已处于同一终态的重复调用保持幂等。
func (s *PendingAskStore) EndPendingAsk(ctx context.Context, id string, in PendingAskEnd) (PendingAsk, error) {
	if err := s.ready(); err != nil {
		return PendingAsk{}, err
	}
	target, err := validatePendingAskEnd(in)
	if err != nil {
		return PendingAsk{}, err
	}
	ask, err := s.GetPendingAsk(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	if ask.Source == PendingAskSourceRouter && in.ActorRole == PendingAskActorRouter {
		return PendingAsk{}, ErrPendingAskUnauthorized
	}
	if ask.Status == target {
		return ask, nil
	}
	if !pendingAskClosableStatus(ask.Status) {
		return PendingAsk{}, ErrPendingAskNotOpen
	}
	now := s.clock()
	nowText := formatPendingAskTime(now)
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_asks
SET status = ?, end_reason = ?, ended_by = ?, ended_at = ?, updated_at = ?
WHERE id = ? AND status = ?`,
		string(target), pendingAskEndReason(in), string(in.ActorRole), nowText, nowText,
		ask.ID, string(ask.Status))
	if err != nil {
		return PendingAsk{}, fmt.Errorf("end pending ask: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return PendingAsk{}, fmt.Errorf("end pending ask rows: %w", err)
	}
	current, err := s.GetPendingAsk(ctx, ask.ID)
	if err != nil {
		return PendingAsk{}, err
	}
	if affected == 0 {
		if current.Status == target {
			return current, nil
		}
		return PendingAsk{}, ErrPendingAskNotOpen
	}
	return current, nil
}

// EndPendingAsksForRequest 按请求归属批量结束仍可撤销的 Ask。
// Router 不得借此撤回自己发出的问题，因此 Router 调用会排除 Router 来源。
func (s *PendingAskStore) EndPendingAsksForRequest(ctx context.Context, scope PendingAskRequestScope, in PendingAskEnd) (int64, error) {
	if err := s.ready(); err != nil {
		return 0, err
	}
	target, err := validatePendingAskEnd(in)
	if err != nil {
		return 0, err
	}
	scope.Source = PendingAskSource(strings.TrimSpace(string(scope.Source)))
	scope.Kind = PendingAskKind(strings.TrimSpace(string(scope.Kind)))
	scope.TaskID = strings.TrimSpace(scope.TaskID)
	scope.RunflowID = strings.TrimSpace(scope.RunflowID)
	scope.NodeID = strings.TrimSpace(scope.NodeID)
	scope.SessionKey = strings.TrimSpace(scope.SessionKey)
	scope.ToolCallID = strings.TrimSpace(scope.ToolCallID)
	if scope.Source != "" && !validPendingAskSource(scope.Source) {
		return 0, fmt.Errorf("%w: invalid source %q", ErrPendingAskInvalid, scope.Source)
	}
	if scope.Kind != "" && scope.Kind != PendingAskKindQuestion && scope.Kind != PendingAskKindApproval {
		return 0, fmt.Errorf("%w: invalid kind %q", ErrPendingAskInvalid, scope.Kind)
	}
	if scope.TaskID == "" && scope.RunflowID == "" && scope.NodeID == "" &&
		scope.SessionKey == "" && scope.ToolCallID == "" {
		return 0, fmt.Errorf("%w: request scope requires an ownership selector", ErrPendingAskInvalid)
	}
	if scope.Source == PendingAskSourceRouter && in.ActorRole == PendingAskActorRouter {
		return 0, ErrPendingAskUnauthorized
	}
	where := []string{"status IN ('pending', 'answering', 'approved')"}
	args := []any{
		string(target), pendingAskEndReason(in), string(in.ActorRole),
		formatPendingAskTime(s.clock()), formatPendingAskTime(s.clock()),
	}
	addEq := func(column, value string) {
		if value == "" {
			return
		}
		where = append(where, column+" = ?")
		args = append(args, value)
	}
	if scope.Source != "" {
		addEq("source", string(scope.Source))
	}
	if in.ActorRole == PendingAskActorRouter && scope.Source == "" {
		where = append(where, "source <> ?")
		args = append(args, string(PendingAskSourceRouter))
	}
	if scope.Kind != "" {
		addEq("kind", string(scope.Kind))
	}
	addEq("task_id", scope.TaskID)
	addEq("runflow_id", scope.RunflowID)
	addEq("node_id", scope.NodeID)
	addEq("session_key", scope.SessionKey)
	addEq("tool_call_id", scope.ToolCallID)
	query := `UPDATE pending_asks
SET status = ?, end_reason = ?, ended_by = ?, ended_at = ?, updated_at = ?
WHERE ` + strings.Join(where, " AND ")
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("end pending asks for request: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("end pending asks for request rows: %w", err)
	}
	return affected, nil
}

// ExpireDuePendingAsks 把已过期且仍可撤销的 Ask 标记为 expired。
// 已被领取执行（executing / execution_unknown）的审批不参与过期清理。
func (s *PendingAskStore) ExpireDuePendingAsks(ctx context.Context, at time.Time) (int, error) {
	if err := s.ready(); err != nil {
		return 0, err
	}
	now := s.clock()
	cutoff := at
	if cutoff.IsZero() {
		cutoff = now
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_asks
SET status = 'expired', end_reason = 'expired', ended_at = ?, updated_at = ?
WHERE status IN ('pending', 'answering', 'approved')
  AND expires_at <> '' AND expires_at <= ?`,
		formatPendingAskTime(now), formatPendingAskTime(now), formatPendingAskTime(cutoff))
	if err != nil {
		return 0, fmt.Errorf("expire pending asks: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("expire pending asks rows: %w", err)
	}
	return int(affected), nil
}

func pendingAskExpired(ask PendingAsk, now time.Time) bool {
	return ask.ExpiresAt != nil && !ask.ExpiresAt.After(now)
}

func (s *PendingAskStore) markPendingAskExpired(ctx context.Context, id string, now time.Time) (PendingAsk, error) {
	nowText := formatPendingAskTime(now)
	_, err := s.db.ExecContext(ctx, `
UPDATE pending_asks
SET status = 'expired', end_reason = 'expired', ended_at = ?, updated_at = ?
WHERE id = ? AND status IN ('pending', 'answering', 'approved')`,
		nowText, nowText, id)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("mark pending ask expired: %w", err)
	}
	return s.GetPendingAsk(ctx, id)
}
