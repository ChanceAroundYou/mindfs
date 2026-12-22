package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

func validPendingAskActorRoleForQuestion(ask PendingAsk, role PendingAskActorRole) bool {
	if !validPendingAskActorRole(role) {
		return false
	}
	switch ask.Source {
	case PendingAskSourceNode:
		return true
	case PendingAskSourceRouter, PendingAskSourceSession:
		return role != PendingAskActorRouter
	default:
		return false
	}
}

func (s *PendingAskStore) loadQuestionAsk(ctx context.Context, id string) (PendingAsk, error) {
	ask, err := s.GetPendingAsk(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	if ask.Kind != PendingAskKindQuestion {
		return PendingAsk{}, ErrPendingAskKindMismatch
	}
	return ask, nil
}

func (s *PendingAskStore) claimQuestionAnswerFailure(ctx context.Context, id string) error {
	current, err := s.GetPendingAsk(ctx, id)
	if err != nil {
		return err
	}
	if current.Status == PendingAskStatusExpired {
		return ErrPendingAskExpired
	}
	return ErrPendingAskNotOpen
}

// ClaimQuestionAnswer 用 CAS 让一个回答者领取待回答问题。
// 领取写入回答与领取令牌；只有之后的可靠交付确认才会进入终态。
func (s *PendingAskStore) ClaimQuestionAnswer(ctx context.Context, id string, in PendingAskAnswerClaim) (PendingAsk, error) {
	if err := s.ready(); err != nil {
		return PendingAsk{}, err
	}
	ask, err := s.loadQuestionAsk(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	if ask.Status != PendingAskStatusPending {
		return PendingAsk{}, ErrPendingAskNotOpen
	}
	if !validPendingAskActorRoleForQuestion(ask, in.AnsweredBy) {
		return PendingAsk{}, ErrPendingAskUnauthorized
	}
	now := s.clock()
	if pendingAskExpired(ask, now) {
		_, markErr := s.markPendingAskExpired(ctx, ask.ID, now)
		if markErr != nil {
			return PendingAsk{}, markErr
		}
		return PendingAsk{}, ErrPendingAskExpired
	}
	if err := ValidatePendingAskAnswer(ask.Questions, in.Answers); err != nil {
		return PendingAsk{}, err
	}
	answerJSON, err := json.Marshal(in.Answers)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("%w: marshal answer: %v", ErrPendingAskAnswerInvalid, err)
	}
	token := strings.TrimSpace(in.ClaimToken)
	if token == "" {
		token = newID("ans")
	}
	nowText := formatPendingAskTime(now)
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_asks
SET status = 'answering', answer_json = ?, answer_claim_token = ?, answer_claimed_by = ?,
    answer_claimed_at = ?, updated_at = ?
WHERE id = ? AND status = 'pending'`,
		string(answerJSON), token, string(in.AnsweredBy), nowText, nowText, ask.ID)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("claim question answer: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return PendingAsk{}, fmt.Errorf("claim question answer rows: %w", err)
	}
	if affected == 0 {
		return PendingAsk{}, s.claimQuestionAnswerFailure(ctx, ask.ID)
	}
	return s.GetPendingAsk(ctx, ask.ID)
}

// AcknowledgeAnswerDelivered 确认回答已投递回原 session_key + tool_call_id。
// 令牌或目标不匹配时不改变状态；重复确认保持幂等。
func (s *PendingAskStore) AcknowledgeAnswerDelivered(ctx context.Context, id string, in PendingAskDeliveryAck) (PendingAsk, error) {
	if err := s.ready(); err != nil {
		return PendingAsk{}, err
	}
	ask, err := s.loadQuestionAsk(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	if ask.AnswerClaimToken == "" || strings.TrimSpace(in.ClaimToken) != ask.AnswerClaimToken {
		return PendingAsk{}, ErrPendingAskClaimMismatch
	}
	sessionKey := strings.TrimSpace(in.SessionKey)
	toolCallID := strings.TrimSpace(in.ToolCallID)
	if sessionKey == "" || toolCallID == "" ||
		sessionKey != ask.SessionKey || toolCallID != ask.ToolCallID {
		return PendingAsk{}, ErrPendingAskTargetMismatch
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
SET status = 'delivered', answer_delivered_at = ?, end_reason = 'delivered',
    ended_at = ?, updated_at = ?
WHERE id = ? AND status = 'answering' AND answer_claim_token = ?`,
		nowText, nowText, nowText, ask.ID, ask.AnswerClaimToken)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("ack question answer delivered: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return PendingAsk{}, fmt.Errorf("ack question answer delivered rows: %w", err)
	}
	current, err := s.GetPendingAsk(ctx, ask.ID)
	if err != nil {
		return PendingAsk{}, err
	}
	if affected == 0 {
		if current.Status == PendingAskStatusDelivered {
			return current, nil
		}
		return PendingAsk{}, ErrPendingAskNotOpen
	}
	return current, nil
}
