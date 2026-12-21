package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
)

// taskQuestionPayloadQuestion 是任务对话 question 卡载荷里的问题结构。
// Claude/Codex 的 AskUserQuestion 都使用同一组字段；q_i / opt_j 只是面向前端的
// 稳定下标，不携带模型侧问题 ID。
type taskQuestionPayloadQuestion struct {
	Question string `json:"question"`
	Header   string `json:"header,omitempty"`
	Options  []struct {
		Label       string `json:"label"`
		Description string `json:"description,omitempty"`
	} `json:"options,omitempty"`
	MultiSelect bool `json:"multiSelect,omitempty"`
}

// PendingAskQuestionsFromTaskPayload 把 question 卡载荷转成 PendingAsk 的问题结构。
// 问题 ID 与前端/会话回答使用的 q_i 保持一致，选项 ID 使用 opt_j；
// 没有结构化 questions 时回退解析原始 input JSON。
func PendingAskQuestionsFromTaskPayload(payloadJSON string) ([]PendingAskQuestion, error) {
	payloadJSON = strings.TrimSpace(payloadJSON)
	if payloadJSON == "" {
		return nil, nil
	}
	payload := map[string]any{}
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		return nil, nil
	}
	rawQuestions, ok := payload["questions"]
	if !ok {
		if input, ok := payload["input"].(string); ok && strings.TrimSpace(input) != "" {
			inputPayload := map[string]any{}
			if err := json.Unmarshal([]byte(input), &inputPayload); err == nil {
				rawQuestions = inputPayload["questions"]
			}
		}
	}
	if rawQuestions == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(rawQuestions)
	if err != nil {
		return nil, fmt.Errorf("encode task questions: %w", err)
	}
	var items []taskQuestionPayloadQuestion
	if err := json.Unmarshal(encoded, &items); err != nil {
		return nil, fmt.Errorf("decode task questions: %w", err)
	}
	out := make([]PendingAskQuestion, 0, len(items))
	for i, item := range items {
		question := PendingAskQuestion{
			ID:            fmt.Sprintf("q_%d", i),
			Question:      strings.TrimSpace(item.Question),
			Header:        strings.TrimSpace(item.Header),
			MultiSelect:   item.MultiSelect,
			AllowFreeText: true,
		}
		for j, option := range item.Options {
			label := strings.TrimSpace(option.Label)
			if label == "" {
				label = fmt.Sprintf("选项 %d", j+1)
			}
			question.Options = append(question.Options, PendingAskOption{
				ID:          fmt.Sprintf("opt_%d", j),
				Label:       label,
				Description: strings.TrimSpace(option.Description),
			})
		}
		out = append(out, question)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// PendingAskAnswerFromLiveAnswers 把会话侧 answers（q_i -> 文本答案）映射成
// PendingAsk 的选项/自由文本结构。命中选项标签或选项 ID 时记 Selected，
// 其余文本记 FreeText；空答案与未知问题键直接拒绝。
func PendingAskAnswerFromLiveAnswers(ask PendingAsk, live map[string]string) (PendingAskAnswer, error) {
	byID := make(map[string]PendingAskQuestion, len(ask.Questions))
	for _, q := range ask.Questions {
		byID[q.ID] = q
	}
	for key := range live {
		if _, ok := byID[key]; !ok {
			return PendingAskAnswer{}, fmt.Errorf("%w: unknown question %q", ErrPendingAskAnswerInvalid, key)
		}
	}
	values := make(map[string]PendingAskAnswerValue, len(byID))
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		q := byID[id]
		text := strings.TrimSpace(live[id])
		if text == "" {
			return PendingAskAnswer{}, fmt.Errorf("%w: question %q has empty answer", ErrPendingAskAnswerInvalid, id)
		}
		value := PendingAskAnswerValue{}
		matched := matchPendingAskOption(q, text)
		if len(matched) > 0 && !q.MultiSelect {
			value.Selected = matched[:1]
			free := strings.TrimSpace(stripPendingAskOptions(q, text))
			if free != "" {
				value.FreeText = free
			}
		} else if len(matched) > 0 && q.MultiSelect && fullySelectedOptions(q, text) {
			value.Selected = matched
		} else {
			value.FreeText = text
		}
		values[id] = value
	}
	return PendingAskAnswer{Values: values}, nil
}

// LiveAnswersFromPendingAskAnswer 把 PendingAsk 的回答还原成会话侧 answers。
// 每个问题都必须有答案；多选按选项标签以「, 」连接，符合前端现有展示约定。
func LiveAnswersFromPendingAskAnswer(ask PendingAsk, answer PendingAskAnswer) (map[string]string, error) {
	out := make(map[string]string, len(ask.Questions))
	for _, q := range ask.Questions {
		value, ok := answer.Values[q.ID]
		if !ok {
			return nil, fmt.Errorf("%w: missing question %q", ErrPendingAskAnswerInvalid, q.ID)
		}
		labels := make([]string, 0, len(value.Selected))
		for _, selected := range value.Selected {
			label := pendingAskOptionLabel(q, selected)
			if label == "" {
				return nil, fmt.Errorf("%w: question %q has unknown option %q", ErrPendingAskAnswerInvalid, q.ID, selected)
			}
			labels = append(labels, label)
		}
		text := strings.Join(labels, ", ")
		if free := strings.TrimSpace(value.FreeText); free != "" {
			if text != "" {
				text += " (" + free + ")"
			} else {
				text = free
			}
		}
		if text == "" {
			return nil, fmt.Errorf("%w: question %q has empty answer", ErrPendingAskAnswerInvalid, q.ID)
		}
		out[q.ID] = text
	}
	return out, nil
}

func matchPendingAskOption(q PendingAskQuestion, text string) []string {
	for _, option := range q.Options {
		if text == option.Label || text == option.ID {
			return []string{option.ID}
		}
	}
	if len(q.Options) < 2 {
		return nil
	}
	parts := strings.Split(text, ",")
	if len(parts) != len(q.Options) {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		found := ""
		for _, option := range q.Options {
			if part == option.Label || part == option.ID {
				found = option.ID
				break
			}
		}
		if found == "" || seen[found] {
			return nil
		}
		seen[found] = true
		out = append(out, found)
	}
	return out
}

func fullySelectedOptions(q PendingAskQuestion, text string) bool {
	return len(matchPendingAskOption(q, text)) > 0
}

func stripPendingAskOptions(q PendingAskQuestion, text string) string {
	for _, option := range q.Options {
		if text == option.Label || text == option.ID {
			return ""
		}
	}
	return text
}

func pendingAskOptionLabel(q PendingAskQuestion, optionID string) string {
	for _, option := range q.Options {
		if option.ID == optionID {
			return option.Label
		}
	}
	return ""
}

// ensureTaskQuestionPendingAsk 为任务提问卡建立统一的 PendingAsk 记录。
// 写入失败只记日志，卡片本身已经落库，不能让 PendingAsk 的投影问题吞掉
// 对话里的提问卡；幂等键与卡片一致，重复广播不会产生第二条。
func (s *ActivityService) ensureTaskQuestionPendingAsk(
	ctx context.Context, task Task, activity *TaskActivity,
	in TaskQuestionInput, runID, nodeID string,
) {
	if s == nil || s.tasks == nil || activity == nil {
		return
	}
	questions, err := PendingAskQuestionsFromTaskPayload(activity.PayloadJSON)
	if err != nil || len(questions) == 0 {
		return
	}
	hash := taskPromptHash(in.SessionKey, in.ToolUseID)
	source := PendingAskSourceSession
	originNode := ""
	if strings.TrimSpace(nodeID) != "" {
		source = PendingAskSourceNode
		originNode = strings.TrimSpace(nodeID)
	}
	_, err = NewPendingAskStore(s.tasks.db).CreatePendingAsk(ctx, PendingAskCreate{
		ID:         "pending-ask:" + hash,
		TaskID:     in.TaskID,
		RunflowID:  runID,
		NodeID:     strings.TrimSpace(nodeID),
		Source:     source,
		Kind:       PendingAskKindQuestion,
		SessionKey: in.SessionKey,
		ToolCallID: in.ToolUseID,
		Questions:  questions,
		OriginNode: originNode,
		RootID:     task.RootID,
		DecisionID: "task-question:" + hash,
	})
	if err != nil && !errors.Is(err, ErrPendingAskExists) {
		log.Printf("[kanban/questions] create pending ask for %s/%s: %v", in.TaskID, in.ToolUseID, err)
	}
}

// markTaskQuestionPendingAskAnswered 让不经 usecase 领取路径的调用方也能把
// 待办推进到 delivered：只有仍处于 pending 时才由这里领取并确认。
// usecase 已领取（answering）的记录留给持有 claim token 的调用方确认。
func (s *ActivityService) markTaskQuestionPendingAskAnswered(ctx context.Context, sessionKey, toolUseID string, answers map[string]string) {
	if s == nil || s.tasks == nil || len(answers) == 0 {
		return
	}
	store := NewPendingAskStore(s.tasks.db)
	ask, err := store.GetPendingAskByToolCall(ctx, sessionKey, toolUseID)
	if err != nil {
		if !errors.Is(err, ErrPendingAskNotFound) {
			log.Printf("[kanban/questions] lookup pending ask for answer %s/%s: %v", sessionKey, toolUseID, err)
		}
		return
	}
	if ask.Status != PendingAskStatusPending {
		return
	}
	converted, err := PendingAskAnswerFromLiveAnswers(ask, answers)
	if err != nil {
		log.Printf("[kanban/questions] convert answer for %s: %v", ask.ID, err)
		return
	}
	token := "task-prompt-ack:" + ask.ID
	claimed, err := store.ClaimQuestionAnswer(ctx, ask.ID, PendingAskAnswerClaim{
		Answers: converted, AnsweredBy: PendingAskActorUser, ClaimToken: token,
	})
	if err != nil {
		log.Printf("[kanban/questions] claim pending ask %s: %v", ask.ID, err)
		return
	}
	if _, err := store.AcknowledgeAnswerDelivered(ctx, ask.ID, PendingAskDeliveryAck{
		ClaimToken: claimed.AnswerClaimToken, SessionKey: sessionKey, ToolCallID: toolUseID,
	}); err != nil && !errors.Is(err, ErrPendingAskAlreadyClaimed) {
		log.Printf("[kanban/questions] acknowledge pending ask %s: %v", ask.ID, err)
	}
}

const routerQuestionPendingAskSessionPrefix = "router-question:"

// RouterQuestionPendingAskID 给出 Router 提问卡在 pending_asks 里的稳定主键。
// 两个 HTTP 入口（统一 /pending-asks/{askId}/answer 与迁移期的活动入口）都由提问
// 卡 id 推出同一个 ask，所以作答能共用一次领取。
func RouterQuestionPendingAskID(actID string) string {
	return "pending-ask:router:" + strings.TrimSpace(actID)
}

// RouterQuestionPendingAskSession 给出 Router 提问待办的虚拟会话键。Router 不在
// 任何会话里，但待办的投递目标要有一致的形状；这个键只是标识，不指向真实会话。
func RouterQuestionPendingAskSession(taskID string) string {
	return routerQuestionPendingAskSessionPrefix + strings.TrimSpace(taskID)
}

// ensureRouterQuestionPendingAsk projects a Router ask_user card into the
// unified pending_asks ledger so it appears in the same user todo/API surface
// as node/session questions and approvals.
func (s *ActivityService) ensureRouterQuestionPendingAsk(ctx context.Context, task Task, actID, question string, options []string, decisionID string) {
	if s == nil || s.tasks == nil {
		return
	}
	actID = strings.TrimSpace(actID)
	question = strings.TrimSpace(question)
	if actID == "" || question == "" {
		return
	}
	opts := make([]PendingAskOption, 0, len(options))
	for i, label := range options {
		label = strings.TrimSpace(label)
		if label == "" {
			continue
		}
		opts = append(opts, PendingAskOption{ID: fmt.Sprintf("opt_%d", i), Label: label})
	}
	_, err := NewPendingAskStore(s.tasks.db).CreatePendingAsk(ctx, PendingAskCreate{
		ID:         RouterQuestionPendingAskID(actID),
		TaskID:     task.ID,
		Source:     PendingAskSourceRouter,
		Kind:       PendingAskKindQuestion,
		SessionKey: RouterQuestionPendingAskSession(task.ID),
		ToolCallID: actID,
		Questions: []PendingAskQuestion{{
			ID:            "q_0",
			Question:      question,
			Options:       opts,
			AllowFreeText: true,
		}},
		RootID:     task.RootID,
		DecisionID: firstNonEmptyString(strings.TrimSpace(decisionID), "router-question:"+actID),
	})
	if err != nil && !errors.Is(err, ErrPendingAskExists) {
		log.Printf("[kanban/questions] create pending ask for router question %s: %v", actID, err)
	}
}

func (s *ActivityService) acknowledgeRouterQuestionPendingAsk(ctx context.Context, taskID, actID string, answers map[string]string, answeredBy string) {
	if s == nil || s.tasks == nil || len(answers) == 0 {
		return
	}
	store := NewPendingAskStore(s.tasks.db)
	ask, err := store.GetPendingAsk(ctx, RouterQuestionPendingAskID(actID))
	if err != nil {
		return
	}
	if ask.Status == PendingAskStatusDelivered {
		return
	}
	role := PendingAskActorRole(strings.TrimSpace(answeredBy))
	if role == "" {
		role = PendingAskActorUser
	}
	values := make(map[string]PendingAskAnswerValue, len(answers))
	for key, value := range answers {
		if q := strings.TrimSpace(value); q != "" {
			values[key] = PendingAskAnswerValue{FreeText: q}
		}
	}
	if len(values) == 0 {
		return
	}
	claimToken := "activity-question:" + actID
	claimed, err := store.ClaimQuestionAnswer(ctx, ask.ID, PendingAskAnswerClaim{
		Answers:    PendingAskAnswer{Values: values},
		AnsweredBy: role,
		ClaimToken: claimToken,
	})
	if err != nil {
		return
	}
	if _, err := store.AcknowledgeAnswerDelivered(ctx, claimed.ID, PendingAskDeliveryAck{
		ClaimToken: claimToken,
		SessionKey: claimed.SessionKey,
		ToolCallID: claimed.ToolCallID,
	}); err != nil {
		log.Printf("[kanban/questions] acknowledge router question pending ask %s: %v", claimed.ID, err)
	}
}
