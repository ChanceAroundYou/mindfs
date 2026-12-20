package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// applyRouteAnswerAsk 执行统一 PendingAsk 代答：CAS 领取 → 投递进节点会话 →
// 成功后确认 delivered；投递失败放回 pending。同一决策重放看到 delivered 时
// 保持幂等。
func (s *ActivityService) applyRouteAnswerAsk(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	userAct *TaskActivity,
	state *routeApplyState,
	action RouterAction,
) error {
	store := NewPendingAskStore(s.tasks.db)
	ask, err := store.GetPendingAsk(ctx, strings.TrimSpace(action.AskID))
	if err != nil {
		return err
	}
	if ask.Status == PendingAskStatusDelivered {
		return nil
	}
	if ask.Source == PendingAskSourceRouter {
		return errors.New("Router 只能由用户回答自己的 ask_user，不能代答")
	}
	converted, err := PendingAskAnswerFromLiveAnswers(ask, action.Answers)
	if err != nil {
		return err
	}
	token := "router-answer-ask"
	if decision != nil && strings.TrimSpace(decision.ID) != "" {
		token = fmt.Sprintf("%s:%s:%d", token, decision.ID, action.Seq)
	} else {
		token = fmt.Sprintf("%s:%d", token, time.Now().UnixNano())
	}
	claimed, err := store.ClaimQuestionAnswer(ctx, ask.ID, PendingAskAnswerClaim{
		Answers: converted, AnsweredBy: PendingAskActorRouter, ClaimToken: token,
	})
	if err != nil {
		if current, getErr := store.GetPendingAsk(ctx, ask.ID); getErr == nil && current.Status == PendingAskStatusDelivered {
			return nil
		}
		return err
	}
	live, err := LiveAnswersFromPendingAskAnswer(claimed, claimed.Answer)
	if err != nil {
		s.releaseAnswerAsk(ctx, store, claimed.ID, token)
		return err
	}
	if s.questionDeliverer == nil {
		s.releaseAnswerAsk(ctx, store, claimed.ID, token)
		return errors.New("node question deliverer not configured")
	}
	if err := s.questionDeliverer.DeliverNodeQuestionAnswer(ctx, task.RootID, claimed.SessionKey, claimed.ToolCallID, live); err != nil {
		s.releaseAnswerAsk(ctx, store, claimed.ID, token)
		return err
	}
	if _, err := store.AcknowledgeAnswerDelivered(ctx, claimed.ID, PendingAskDeliveryAck{
		ClaimToken: token, SessionKey: claimed.SessionKey, ToolCallID: claimed.ToolCallID,
	}); err != nil {
		return err
	}
	if _, _, err := s.MarkTaskQuestionAnswered(ctx, claimed.SessionKey, claimed.ToolCallID, live); err != nil {
		return err
	}
	if userAct == nil {
		return nil
	}
	return s.replyAfterAnswerAsk(ctx, decision, task, userAct, state, action, claimed)
}

func (s *ActivityService) releaseAnswerAsk(ctx context.Context, store *PendingAskStore, id, token string) {
	_, _ = store.ReleaseQuestionAnswerClaim(ctx, id, token)
}

func (s *ActivityService) replyAfterAnswerAsk(
	ctx context.Context, decision *RouterDecision, task Task,
	userAct *TaskActivity, state *routeApplyState, action RouterAction, ask PendingAsk,
) error {
	notice := fmt.Sprintf("已代答「%s」节点的提问。", firstNonEmptyString(ask.NodeID, "任务"))
	act := state.take()
	if act == nil {
		act = s.newAgentActivity(task, CommentWorkflowChoiceEmpty)
		act.Body = notice
		act.Status = ActivityStatusCompleted
		if err := s.insertRouteReply(ctx, act, false); err != nil {
			return err
		}
	} else {
		if err := s.activities.UpdateBody(ctx, act.ID, notice); err != nil {
			return err
		}
		if err := s.activities.UpdateStatus(ctx, act.ID, ActivityStatusCompleted, nil); err != nil {
			return err
		}
		act.Body = notice
		act.Status = ActivityStatusCompleted
	}
	fields, err := s.markRouteReply(ctx, decision, userAct, act, action)
	if err != nil {
		return err
	}
	s.broadcastUpdated(act, map[string]any{
		"body": notice, "status": ActivityStatusCompleted,
		"purpose": fields["purpose"], "ordinal": action.Seq,
		"reply_to_id": routeUserActivityID(userAct), "router_decision_id": decision.ID,
	})
	return nil
}
