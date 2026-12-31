package mindfs

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
)

// applyRouteAnswerAsk 执行统一 PendingAsk 代答：CAS 领取 → 投递进节点会话 →
// 成功后确认 delivered；投递失败放回 pending。同一决策重放看到 delivered 时
// 保持幂等。回执不落 task_activities（G-WTQ 退役）：答案的真值是节点会话与
// pending_asks 状态，用户可见文本由 Router 会话转录承载。
func (s *ActivityService) applyRouteAnswerAsk(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	userAct *TaskActivity,
	state *routeApplyState,
	action RouterAction,
) error {
	askID := strings.TrimSpace(action.AskID)
	if askID == "" {
		return errors.New("router_answer_ask requires ask_id; legacy waiting-node answers are retired")
	}
	store := NewPendingAskStore(s.tasks.db)
	ask, err := store.GetPendingAsk(ctx, askID)
	if err != nil {
		return err
	}
	// Legacy batch replay treats a closed question as a no-op. Only an
	// individual project action can acquire a receipt for the original answer.
	delivered := func(current PendingAsk) error {
		if state != nil {
			return nil
		}
		return matchRouteAnswerReceipt(current, decision, task, action)
	}
	if ask.Status == PendingAskStatusDelivered {
		return delivered(ask)
	}
	if ask.Kind != PendingAskKindQuestion {
		return fmt.Errorf("pending ask %s is %s, not a question", ask.ID, ask.Kind)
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
			return delivered(current)
		}
		return err
	}
	live, err := LiveAnswersFromPendingAskAnswer(claimed, claimed.Answer)
	if err != nil {
		s.releaseAnswerAsk(ctx, store, claimed.ID, token)
		return err
	}
	var deliverErr error
	if isWorkflowQuestionToolCallID(claimed.ToolCallID) {
		activityID := workflowQuestionAnswerActivityID(claimed)
		if routeUserActivityID(userAct) != "" {
			activityID = routeUserActivityID(userAct)
		}
		deliverErr = deliverWorkflowQuestionAnswer(ctx, s.nodeAnswerer, task.RootID, task.ID,
			claimed, live, activityID)
	} else {
		if s.questionDeliverer == nil {
			deliverErr = errors.New("node question deliverer not configured")
		} else {
			deliverErr = s.questionDeliverer.DeliverNodeQuestionAnswer(ctx, task.RootID, claimed.SessionKey, claimed.ToolCallID, live)
		}
	}
	if deliverErr != nil {
		s.releaseAnswerAsk(ctx, store, claimed.ID, token)
		return deliverErr
	}
	if _, err := store.AcknowledgeAnswerDelivered(ctx, claimed.ID, PendingAskDeliveryAck{
		ClaimToken: token, SessionKey: claimed.SessionKey, ToolCallID: claimed.ToolCallID,
	}); err != nil {
		return err
	}
	// task_activities 退役后不再有回执行：答案本身活在节点会话的工具结果与
	// pending_asks 的 delivered 状态里，这次 router_answer_ask 工具调用留在
	// Router 会话转录 —— 再落一行只是同一段历史的第二份拷贝。
	return nil
}

func (s *ActivityService) releaseAnswerAsk(ctx context.Context, store *PendingAskStore, id, token string) {
	_, _ = store.ReleaseQuestionAnswerClaim(ctx, id, token)
}

// A delivered answer is idempotent only for the action that claimed it.
func matchRouteAnswerReceipt(ask PendingAsk, decision *RouterDecision, task Task, action RouterAction) error {
	if decision == nil || strings.TrimSpace(decision.ID) == "" || ask.ID != strings.TrimSpace(action.AskID) ||
		ask.RootID != task.RootID || ask.TaskID != task.ID || ask.Kind != PendingAskKindQuestion ||
		ask.Source != PendingAskSourceNode || ask.Status != PendingAskStatusDelivered ||
		ask.AnswerClaimedBy != PendingAskActorRouter || ask.SessionKey == "" || ask.ToolCallID == "" ||
		ask.AnswerClaimToken != fmt.Sprintf("router-answer-ask:%s:%d", decision.ID, action.Seq) {
		return ErrPendingAskClaimMismatch
	}
	answer, err := PendingAskAnswerFromLiveAnswers(ask, action.Answers)
	if err != nil || !reflect.DeepEqual(answer, ask.Answer) {
		return ErrPendingAskClaimMismatch
	}
	return nil
}
