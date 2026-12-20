package kanban

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"
)

// TaskQuestionInput 是会话 ask_user 事件映射到任务对话所需的全部信息。
// Body 是给人看的一行摘要；PayloadJSON 保留结构化 questions/agent，前端据此
// 复用 AskUserQuestionCard 渲染。
type TaskQuestionInput struct {
	TaskID      string
	SessionKey  string
	ToolUseID   string
	Body        string
	PayloadJSON string
}

// RecordTaskQuestion 把一次 ask_user 落成任务对话里的 question 卡。
//
// 幂等键是 (session_key, tool_use_id)：同一个 tool call 被重复广播（SDK 两条
// 路径/重放）只能有一张卡。工作流节点会话会顺带绑定当前活动的 RunflowNode。
func (s *ActivityService) RecordTaskQuestion(ctx context.Context, in TaskQuestionInput) (*TaskActivity, bool, error) {
	if s == nil || s.tasks == nil {
		return nil, false, errors.New("activity service task store required")
	}
	in.TaskID = strings.TrimSpace(in.TaskID)
	in.SessionKey = strings.TrimSpace(in.SessionKey)
	in.ToolUseID = strings.TrimSpace(in.ToolUseID)
	if in.TaskID == "" || in.SessionKey == "" || in.ToolUseID == "" {
		return nil, false, errors.New("task id, session key and tool use id required")
	}
	task, err := s.tasks.GetTask(ctx, in.TaskID)
	if err != nil {
		return nil, false, err
	}

	var runID, runflowNodeID, nodeID string
	if runflowNode, err := s.tasks.RunflowNodeBySessionKey(ctx, in.TaskID, in.SessionKey); err == nil {
		runID, runflowNodeID, nodeID = runflowNode.RunID, runflowNode.ID, runflowNode.NodeID
	} else if !errors.Is(err, ErrRunflowNodeNotFound) {
		return nil, false, err
	}

	body := strings.TrimSpace(in.Body)
	if body == "" {
		body = "需要你确认"
	}
	activity := &TaskActivity{
		ID:            "q-" + taskPromptHash(in.SessionKey, in.ToolUseID),
		TaskID:        in.TaskID,
		RootID:        task.RootID,
		Type:          ActivityTypeQuestion,
		Author:        "agent",
		Role:          RoleAgent,
		Body:          body,
		Status:        ActivityStatusWaitingUser,
		SessionKey:    in.SessionKey,
		ToolUseID:     in.ToolUseID,
		PayloadJSON:   strings.TrimSpace(in.PayloadJSON),
		RunID:         runID,
		RunflowNodeID: runflowNodeID,
	}
	store := NewActivityStore(s.tasks.db)
	created, err := store.InsertOrIgnore(ctx, activity)
	if err != nil {
		return nil, false, err
	}
	if !created {
		existing, err := store.Get(ctx, activity.ID)
		if err != nil {
			return nil, false, err
		}
		s.ensureTaskQuestionPendingAsk(ctx, task, existing, in, runID, nodeID)
		return existing, false, nil
	}
	s.broadcastCreated(activity)
	s.ensureTaskQuestionPendingAsk(ctx, task, activity, in, runID, nodeID)
	// 同一会话里更早的等待卡此刻已经不可能被回答：Agent 用新的 tool_use_id
	// 重问了一次，旧卡既不会被去重命中（键是 tool_use_id）也不会被任何收尾
	// 路径碰到。而前端锁输入框读的是**最早**那张等待卡 —— 留着它，用户答完
	// 新卡之后界面照样卡死（现场 #104）。
	if err := s.closeQuestionsBefore(ctx, store, activity.SessionKey, activity.CreatedAt, activity.ID); err != nil {
		// 收口失败不影响新卡本身：下一张卡进来时还会再扫一次。
		log.Printf("[kanban/questions] supersede older cards in %s: %v", activity.SessionKey, err)
	}
	return activity, true, nil
}

// supersededByNewerQuestion 是旧等待卡被收口时写给用户的说明。
const supersededByNewerQuestion = "已被更新的提问取代"

// closeQuestionsBefore 把同一会话里创建时间更早、仍 waiting_user 的提问卡收口。
// 只动提问卡（type=question），不动 HumanGate 等其它等待态活动。
func (s *ActivityService) closeQuestionsBefore(
	ctx context.Context,
	store *ActivityStore,
	sessionKey string,
	cutoff time.Time,
	keepID string,
) error {
	open, err := store.OpenQuestionsBySession(ctx, sessionKey)
	if err != nil {
		return err
	}
	reason := supersededByNewerQuestion
	for _, question := range open {
		if question.ID == keepID || !question.CreatedAt.Before(cutoff) {
			continue
		}
		updated, changed, err := store.ResolvePrompt(ctx, question.ID, ActivityStatusCancelled, question.PayloadJSON, &reason)
		if err != nil {
			return err
		}
		if changed {
			if _, err := NewPendingAskStore(s.tasks.db).EndNodeQuestionAskForToolCall(ctx, sessionKey, question.ToolUseID, reason); err != nil {
				log.Printf("[kanban/questions] close superseded pending ask in %s: %v", sessionKey, err)
			}
			s.broadcastUpdated(updated, map[string]any{"status": ActivityStatusCancelled, "summary": reason})
		}
	}
	return nil
}

// taskPromptHash 用 64 位稳定哈希做 Prompt 卡 id。不能截短 session/tool id：
// 同一会话里连续的 tool_use_id 前缀高度相似，截断会撞卡。
func taskPromptHash(sessionKey, toolUseID string) string {
	sum := sha256.Sum256([]byte(sessionKey + "\x00" + toolUseID))
	return hex.EncodeToString(sum[:8])
}

// MarkTaskQuestionAnswered 把任务提问卡收成 completed，并把答案合并进 payload。
//
// 会话查看器和任务对话都走这里；同一张卡重复提交是幂等的（先到的答案赢），
// 不会把后来/重放的答案覆盖上去。
func (s *ActivityService) MarkTaskQuestionAnswered(ctx context.Context, sessionKey, toolUseID string, answers map[string]string) (*TaskActivity, bool, error) {
	if s == nil || s.tasks == nil {
		return nil, false, errors.New("activity service task store required")
	}
	sessionKey = strings.TrimSpace(sessionKey)
	toolUseID = strings.TrimSpace(toolUseID)
	if sessionKey == "" || toolUseID == "" {
		return nil, false, errors.New("session key and tool use id required")
	}
	store := NewActivityStore(s.tasks.db)
	question, err := store.QuestionByToolUseID(ctx, sessionKey, toolUseID)
	if errors.Is(err, ErrActivityNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	payload := map[string]any{}
	if strings.TrimSpace(question.PayloadJSON) != "" {
		if err := json.Unmarshal([]byte(question.PayloadJSON), &payload); err != nil {
			payload = map[string]any{}
		}
	}
	alreadyAnswered := hasPromptAnswers(payload)
	// 空答案只表示会话先收口（tool_call_update complete），不能写 answers:null：
	// 否则迟到的真实答案会被误判成「已经答过」。
	if len(answers) > 0 {
		payload["answers"] = answers
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, false, err
	}
	if question.Status == ActivityStatusCompleted {
		// 会话先收到 complete、任务卡已 completed 但没答案时，允许真实答案补一次。
		// 以原 payload 做 CAS，重复/并发补写只有第一个生效，不覆盖已有答案。
		if len(answers) == 0 || alreadyAnswered {
			s.markTaskQuestionPendingAskAnswered(ctx, sessionKey, toolUseID, answers)
			return question, false, nil
		}
		updated, changed, err := store.FillCompletedPromptPayload(ctx, question.ID, question.PayloadJSON, string(encoded))
		if err != nil {
			return nil, false, err
		}
		if changed {
			s.markTaskQuestionPendingAskAnswered(ctx, sessionKey, toolUseID, answers)
			s.broadcastUpdated(updated, map[string]any{
				"payload_json": string(encoded),
			})
		}
		return updated, changed, nil
	}
	if question.Status != ActivityStatusWaitingUser {
		return question, false, nil
	}
	updated, changed, err := store.ResolvePrompt(ctx, question.ID, ActivityStatusCompleted, string(encoded), nil)
	if err != nil {
		return nil, false, err
	}
	if changed {
		s.markTaskQuestionPendingAskAnswered(ctx, sessionKey, toolUseID, answers)
		s.broadcastUpdated(updated, map[string]any{
			"status":       ActivityStatusCompleted,
			"payload_json": string(encoded),
		})
		// 提问卡收口就是任务卡徽标（pending_approval / router_ask）退场的时刻。
		// 活动更新只喂对话流，看板卡片要等 task.updated 才会重拉；不在这里推，
		// 问号会一直留在卡上直到下一个别的事件（用户反馈 2026-12-11）。
		s.notifyTaskCard(ctx, question.TaskID)
	}
	return updated, changed, nil
}

// CloseOpenTaskQuestions 收口某会话里所有仍等待回答的提问卡（cancelled）。
//
// 触发点是回合终结和提问工具失败（failed/cancelled）。任务对话在存在 waiting
// 卡时挡住输入框，所以一张已经不可能回答的卡必须退出等待态，否则用户既答不了
// 也发不了新消息。只动 waiting_user 行；已答的卡（complete 先到/答案已写）
// 不受影响。返回实际收口的卡数。
func (s *ActivityService) CloseOpenTaskQuestions(ctx context.Context, sessionKey, reason string) (int, error) {
	if s == nil || s.tasks == nil {
		return 0, errors.New("activity service task store required")
	}
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return 0, nil
	}
	store := NewActivityStore(s.tasks.db)
	open, err := store.OpenQuestionsBySession(ctx, sessionKey)
	if err != nil {
		return 0, err
	}
	reason = strings.TrimSpace(reason)
	if _, err := NewPendingAskStore(s.tasks.db).EndOpenNodeQuestionAsksForSession(ctx, sessionKey, reason); err != nil {
		log.Printf("[kanban/questions] close pending asks in %s: %v", sessionKey, err)
	}
	closed := 0
	touched := map[string]struct{}{}
	for _, question := range open {
		var summary *string
		if reason != "" {
			summary = &reason
		}
		updated, changed, err := store.ResolvePrompt(ctx, question.ID, ActivityStatusCancelled, question.PayloadJSON, summary)
		if err != nil {
			return closed, err
		}
		if !changed {
			continue
		}
		closed++
		touched[question.TaskID] = struct{}{}
		changes := map[string]any{"status": ActivityStatusCancelled}
		if summary != nil {
			changes["summary"] = *summary
		}
		s.broadcastUpdated(updated, changes)
	}
	// 卡收口了，任务卡上的等待徽标也必须退场；不能等下一次别的事件。
	for taskID := range touched {
		s.notifyTaskCard(ctx, taskID)
	}
	return closed, nil
}

// hasPromptAnswers 判断 payload 里是否已有本次答案。空 map 不算答过，
// 但仍由调用方按「空答案不收口」处理。
func hasPromptAnswers(payload map[string]any) bool {
	answers, ok := payload["answers"].(map[string]any)
	return ok && len(answers) > 0
}
