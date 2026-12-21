package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// GetPendingAskByToolCall 找到会话里某个工具调用对应的待办（通常是 Node 的
// ask_user 提问）。同一工具调用可能先收口再迟到补答，因此取最新一条。
func (s *PendingAskStore) GetPendingAskByToolCall(ctx context.Context, sessionKey, toolCallID string) (PendingAsk, error) {
	if err := s.ready(); err != nil {
		return PendingAsk{}, err
	}
	sessionKey = strings.TrimSpace(sessionKey)
	toolCallID = strings.TrimSpace(toolCallID)
	if sessionKey == "" || toolCallID == "" {
		return PendingAsk{}, fmt.Errorf("%w: session key and tool call id are required", ErrPendingAskInvalid)
	}
	ask, err := scanPendingAsk(s.db.QueryRowContext(ctx,
		`SELECT `+pendingAskColumns+` FROM pending_asks
		 WHERE session_key = ? AND tool_call_id = ? AND kind = ?
		 ORDER BY created_at DESC, id DESC LIMIT 1`,
		sessionKey, toolCallID, string(PendingAskKindQuestion)))
	if errors.Is(err, sql.ErrNoRows) {
		return PendingAsk{}, ErrPendingAskNotFound
	}
	if err != nil {
		return PendingAsk{}, fmt.Errorf("get pending ask by tool call: %w", err)
	}
	return ask, nil
}

// ReleaseQuestionAnswerClaim 在投递失败时把已领取的回答放回待回答状态，
// 允许用户或 Router 重试；只有持有同一领取凭据且仍处于 answering 的请求可释放。
func (s *PendingAskStore) ReleaseQuestionAnswerClaim(ctx context.Context, id, claimToken string) (PendingAsk, error) {
	if err := s.ready(); err != nil {
		return PendingAsk{}, err
	}
	ask, err := s.loadQuestionAsk(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	claimToken = strings.TrimSpace(claimToken)
	if claimToken == "" || ask.AnswerClaimToken != claimToken {
		return PendingAsk{}, ErrPendingAskClaimMismatch
	}
	if ask.Status == PendingAskStatusDelivered {
		return ask, nil
	}
	if ask.Status != PendingAskStatusAnswering {
		return PendingAsk{}, ErrPendingAskNotOpen
	}
	nowText := formatPendingAskTime(s.clock())
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_asks
SET status = 'pending', answer_claim_token = '', answer_claimed_by = '',
    answer_claimed_at = '', updated_at = ?
WHERE id = ? AND status = 'answering' AND answer_claim_token = ?`,
		nowText, ask.ID, claimToken)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("release question answer claim: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return PendingAsk{}, fmt.Errorf("release question answer claim rows: %w", err)
	}
	if affected == 0 {
		return PendingAsk{}, ErrPendingAskClaimMismatch
	}
	return s.GetPendingAsk(ctx, ask.ID)
}

// EndOpenNodeQuestionAsksForSession 在提问工具调用结束/回合收口后关闭该会话里
// 仍开放的 Node 提问待办，避免留下无人能答的 pending_asks。
func (s *PendingAskStore) EndOpenNodeQuestionAsksForSession(ctx context.Context, sessionKey, reason string) (int64, error) {
	if err := s.ready(); err != nil {
		return 0, err
	}
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return 0, fmt.Errorf("%w: session key is required", ErrPendingAskInvalid)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "node question closed"
	}
	nowText := formatPendingAskTime(s.clock())
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_asks
SET status = 'cancelled', answer_claim_token = '', answer_claimed_by = '',
    answer_claimed_at = '', end_reason = ?, ended_by = ?, ended_at = ?, updated_at = ?
WHERE session_key = ? AND kind = ? AND source IN (?, ?) AND status IN ('pending', 'answering')`,
		reason, string(PendingAskActorController), nowText, nowText,
		sessionKey, string(PendingAskKindQuestion), string(PendingAskSourceNode), string(PendingAskSourceSession))
	if err != nil {
		return 0, fmt.Errorf("end open node question asks: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("end open node question asks rows: %w", err)
	}
	return affected, nil
}

// EndOpenSessionQuestionAsksExceptToolCall 收口会话里除指定工具调用之外的开放
// 问题待办：新提问到达时，同会话更早的待办已不可能被回答。
func (s *PendingAskStore) EndOpenSessionQuestionAsksExceptToolCall(ctx context.Context, sessionKey, keepToolCallID, reason string) (int64, error) {
	if err := s.ready(); err != nil {
		return 0, err
	}
	sessionKey = strings.TrimSpace(sessionKey)
	keepToolCallID = strings.TrimSpace(keepToolCallID)
	if sessionKey == "" || keepToolCallID == "" {
		return 0, fmt.Errorf("%w: session key and tool call id are required", ErrPendingAskInvalid)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "node question closed"
	}
	nowText := formatPendingAskTime(s.clock())
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_asks
SET status = 'cancelled', answer_claim_token = '', answer_claimed_by = '',
    answer_claimed_at = '', end_reason = ?, ended_by = ?, ended_at = ?, updated_at = ?
WHERE session_key = ? AND kind = ? AND source IN (?, ?) AND status IN ('pending', 'answering')
  AND tool_call_id != ?`,
		reason, string(PendingAskActorController), nowText, nowText,
		sessionKey, string(PendingAskKindQuestion), string(PendingAskSourceNode), string(PendingAskSourceSession), keepToolCallID)
	if err != nil {
		return 0, fmt.Errorf("end open session question asks: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("end open session question asks rows: %w", err)
	}
	return affected, nil
}

// EndOpenRouterQuestionAsksForTask 收口任务里除 keepAskID 之外仍开放的 Router
// 提问待办：Router 发出新提问时，更早且未被回答的提问已不可能被回答。
func (s *PendingAskStore) EndOpenRouterQuestionAsksForTask(ctx context.Context, taskID, keepAskID, reason string) (int64, error) {
	if err := s.ready(); err != nil {
		return 0, err
	}
	taskID = strings.TrimSpace(taskID)
	keepAskID = strings.TrimSpace(keepAskID)
	if taskID == "" || keepAskID == "" {
		return 0, fmt.Errorf("%w: task id and ask id are required", ErrPendingAskInvalid)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "router question superseded"
	}
	nowText := formatPendingAskTime(s.clock())
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_asks
SET status = 'cancelled', answer_claim_token = '', answer_claimed_by = '',
    answer_claimed_at = '', end_reason = ?, ended_by = ?, ended_at = ?, updated_at = ?
WHERE task_id = ? AND kind = ? AND source = ? AND status IN ('pending', 'answering')
  AND id != ?`,
		reason, string(PendingAskActorController), nowText, nowText,
		taskID, string(PendingAskKindQuestion), string(PendingAskSourceRouter), keepAskID)
	if err != nil {
		return 0, fmt.Errorf("end open router question asks: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("end open router question asks rows: %w", err)
	}
	return affected, nil
}

// EndNodeQuestionAskForToolCall 关闭单个工具调用对应的待办（例如提问工具失败、
// 新的提问覆盖旧卡）。已经交付的请求保持 delivered 不受影响。
func (s *PendingAskStore) EndNodeQuestionAskForToolCall(ctx context.Context, sessionKey, toolCallID, reason string) (int64, error) {
	if err := s.ready(); err != nil {
		return 0, err
	}
	sessionKey = strings.TrimSpace(sessionKey)
	toolCallID = strings.TrimSpace(toolCallID)
	if sessionKey == "" || toolCallID == "" {
		return 0, fmt.Errorf("%w: session key and tool call id are required", ErrPendingAskInvalid)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "node question closed"
	}
	nowText := formatPendingAskTime(s.clock())
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_asks
SET status = 'cancelled', answer_claim_token = '', answer_claimed_by = '',
    answer_claimed_at = '', end_reason = ?, ended_by = ?, ended_at = ?, updated_at = ?
WHERE session_key = ? AND tool_call_id = ? AND source = ? AND kind = ?
  AND status IN ('pending', 'answering')`,
		reason, string(PendingAskActorController), nowText, nowText,
		sessionKey, toolCallID, string(PendingAskSourceNode), string(PendingAskKindQuestion))
	if err != nil {
		return 0, fmt.Errorf("end node question ask: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("end node question ask rows: %w", err)
	}
	return affected, nil
}
