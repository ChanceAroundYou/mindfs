package kanban

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
)

// Router 提问的新运行时真值：只落 PendingAsk，不再写提问活动行。
//
// ask_user 的正文本来就在 Router 会话转录里（决策动作），提问卡只是「等你回答」
// 的投影；回答也不是新的一条活动留言，而是下一条用户留言（message_queue，
// 幂等键 answer:<askID>）。回答只认 pending_asks 主键；迁移前的旧提问活动卡
// 已退役（见 ErrLegacyQuestionRetired）。

// createRouterQuestionAsk 为一次 Router ask_user 动作落一条 Router 提问待办。
// ID/ToolCallID 由决策 ID + 动作序号确定：决策重放命中同一条，不重复打扰用户。
// 落新卡前收口该任务更早的开放 Router 提问（旧问题已不可能被回答）。
func (s *ActivityService) createRouterQuestionAsk(
	ctx context.Context,
	task Task,
	decisionID string,
	seq int,
	question string,
	options []string,
) (PendingAsk, error) {
	if s == nil || s.tasks == nil {
		return PendingAsk{}, errors.New("activity service requires a task store")
	}
	question = strings.TrimSpace(question)
	if question == "" {
		return PendingAsk{}, errors.New("router question text is required")
	}
	effectID := routerEventEffectID(strings.TrimSpace(decisionID), seq)
	if effectID == "" {
		effectID = "act-rtrq-" + newID("rq")
	}
	askID := RouterQuestionPendingAskID(effectID)
	store := NewPendingAskStore(s.tasks.db)
	if _, err := store.EndOpenRouterQuestionAsksForTask(ctx, task.ID, askID, "已被更新的提问取代"); err != nil {
		return PendingAsk{}, err
	}
	opts := make([]PendingAskOption, 0, len(options))
	for i, label := range options {
		label = strings.TrimSpace(label)
		if label == "" {
			continue
		}
		opts = append(opts, PendingAskOption{ID: fmt.Sprintf("opt_%d", i), Label: label})
	}
	ask, err := store.CreatePendingAsk(ctx, PendingAskCreate{
		ID:         askID,
		TaskID:     task.ID,
		Source:     PendingAskSourceRouter,
		Kind:       PendingAskKindQuestion,
		SessionKey: RouterQuestionPendingAskSession(task.ID),
		ToolCallID: effectID,
		Questions: []PendingAskQuestion{{
			ID:            "q_0",
			Question:      question,
			Options:       opts,
			AllowFreeText: true,
		}},
		RootID:     task.RootID,
		DecisionID: firstNonEmptyString(strings.TrimSpace(decisionID), "router-question:"+effectID),
	})
	if errors.Is(err, ErrPendingAskExists) {
		existing, getErr := store.GetPendingAsk(ctx, askID)
		if getErr == nil {
			return existing, nil
		}
		err = getErr
	}
	if err != nil {
		return PendingAsk{}, err
	}
	return ask, nil
}

// routerQuestionAskByID 按问题 ID 找一条 Router 提问待办。questionID 是待办主键
// （pending_asks 主键）；旧提问活动卡已退役。
func (s *ActivityService) routerQuestionAskByID(ctx context.Context, taskID, questionID string) (PendingAsk, error) {
	if s == nil || s.tasks == nil {
		return PendingAsk{}, errors.New("activity service requires a task store")
	}
	questionID = strings.TrimSpace(questionID)
	if questionID == "" {
		return PendingAsk{}, errors.New("question id is required")
	}
	ask, err := NewPendingAskStore(s.tasks.db).GetPendingAsk(ctx, questionID)
	if err != nil {
		return PendingAsk{}, err
	}
	if ask.Kind != PendingAskKindQuestion || ask.Source != PendingAskSourceRouter ||
		strings.TrimSpace(ask.TaskID) != strings.TrimSpace(taskID) {
		return PendingAsk{}, ErrPendingAskKindMismatch
	}
	return ask, nil
}

// AnswerRouterQuestionAsk 完成一次 Router 提问回答的完整生命周期：
// 领取 → 回答落成下一条用户留言（message_queue）→ 确认 delivered。
//
// 幂等：留言幂等键 answer:<askID> 让重放命中同一条；已 delivered 直接返回。
// 领取中断（answering 且同令牌）时重试投递，留言已发出则只补确认。
func (s *ActivityService) AnswerRouterQuestionAsk(
	ctx context.Context,
	task Task,
	ask PendingAsk,
	liveAnswers map[string]string,
	answeredBy string,
) (PendingAsk, error) {
	if s == nil || s.tasks == nil {
		return PendingAsk{}, errors.New("activity service requires a task store")
	}
	store := NewPendingAskStore(s.tasks.db)
	if ask.Status == PendingAskStatusDelivered {
		return ask, nil
	}
	live, err := PendingAskAnswerFromLiveAnswers(ask, liveAnswers)
	if err != nil {
		return PendingAsk{}, err
	}
	role := PendingAskActorRole(strings.TrimSpace(answeredBy))
	if role == "" {
		role = PendingAskActorUser
	}
	if role == PendingAskActorRouter {
		return PendingAsk{}, fmt.Errorf("%w: Router cannot answer its own question", ErrPendingAskUnauthorized)
	}
	token := "router-question:" + ask.ID
	claimed, err := store.ClaimQuestionAnswer(ctx, ask.ID, PendingAskAnswerClaim{
		Answers:    live,
		AnsweredBy: role,
		ClaimToken: token,
	})
	if err != nil {
		if errors.Is(err, ErrPendingAskNotOpen) {
			current, getErr := store.GetPendingAsk(ctx, ask.ID)
			if getErr == nil {
				if current.Status == PendingAskStatusDelivered {
					return current, nil
				}
				if current.Status == PendingAskStatusAnswering && current.AnswerClaimToken == token {
					// 上次领取后投递中断：留言幂等键保证重放同一条。
					claimed = current
					err = nil
				}
			}
		}
		if err != nil {
			return PendingAsk{}, err
		}
	}
	text := routerQuestionAnswerText(ask.Questions, liveAnswers)
	if _, _, postErr := s.PostTaskMessage(ctx, TaskMessageInput{
		RootID:          task.RootID,
		TaskID:          task.ID,
		Body:            text,
		ClientMessageID: "answer:" + ask.ID,
		routerAnswerID:  claimed.ID,
		Source:          "router-question:" + ask.ID,
	}); postErr != nil {
		if _, releaseErr := store.ReleaseQuestionAnswerClaim(ctx, claimed.ID, token); releaseErr != nil {
			log.Printf("[kanban/questions] release router question claim %s: %v", claimed.ID, releaseErr)
		}
		return PendingAsk{}, postErr
	}
	updated, ackErr := store.AcknowledgeAnswerDelivered(ctx, claimed.ID, PendingAskDeliveryAck{
		ClaimToken: token,
		SessionKey: claimed.SessionKey,
		ToolCallID: claimed.ToolCallID,
	})
	if ackErr != nil {
		// 留言已发出：收口失败只留日志，回答本身已经送达。
		log.Printf("[kanban/questions] acknowledge router question %s: %v", claimed.ID, ackErr)
		updated = claimed
	}
	s.markTurnTaskRunning(ctx, task.ID)
	s.notifyTaskCard(ctx, task.ID)
	return updated, nil
}

// AnswerRouterQuestionText 回答一条 Router 提问（外部通道如飞书：一次点击一段文字）。
// questionID 是 pending_asks 待办主键；迁移期旧活动卡只返回退役错误。
func (s *ActivityService) AnswerRouterQuestionText(
	ctx context.Context,
	taskID, questionID, text, answeredBy string,
) error {
	task, err := s.tasks.GetTask(ctx, strings.TrimSpace(taskID))
	if err != nil {
		return err
	}
	ask, err := s.routerQuestionAskByID(ctx, taskID, questionID)
	if err != nil {
		if legacyErr := s.legacyQuestionCardError(ctx, taskID, questionID); legacyErr != nil {
			return legacyErr
		}
		return err
	}
	live := map[string]string{}
	if len(ask.Questions) > 0 {
		live[ask.Questions[0].ID] = strings.TrimSpace(text)
	}
	_, err = s.AnswerRouterQuestionAsk(ctx, task, ask, live, answeredBy)
	return err
}

// routerQuestionAnswerText 把回答渲染成用户留言正文：
// questionAnswerBody 同形（「问题 → 答案」，无题干时只放答案）。
func routerQuestionAnswerText(questions []PendingAskQuestion, liveAnswers map[string]string) string {
	lines := make([]string, 0, len(questions))
	for _, q := range questions {
		answer := strings.TrimSpace(liveAnswers[q.ID])
		if answer == "" {
			continue
		}
		label := strings.TrimSpace(q.Question)
		if label == "" {
			lines = append(lines, answer)
			continue
		}
		lines = append(lines, label+" → "+answer)
	}
	if len(lines) > 0 {
		return strings.Join(lines, "\n")
	}
	keys := make([]string, 0, len(liveAnswers))
	for key := range liveAnswers {
		if strings.TrimSpace(liveAnswers[key]) != "" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		lines = append(lines, strings.TrimSpace(liveAnswers[key]))
	}
	return strings.Join(lines, "\n")
}
