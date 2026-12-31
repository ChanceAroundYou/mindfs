package mindfs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"strings"
)

// TaskQuestionInput 是会话 ask_user 事件映射到任务待办所需的全部信息。
// Body 是给人看的一行摘要；PayloadJSON 保留结构化 questions/agent，提问载荷
// 原样进入 PendingAsk，回答入口按问题 ID 作答。
type TaskQuestionInput struct {
	TaskID      string
	SessionKey  string
	ToolUseID   string
	Body        string
	PayloadJSON string
}

// RecordTaskQuestion 把一次 ask_user 落成统一待办（pending_asks 真值）。
//
// 幂等键是 (session_key, tool_use_id)：同一个 tool call 被重复广播（SDK 两条
// 路径/重放）只会有一条待办。工作流节点会话会顺带绑定当前活动的 RunflowNode。
// task_activities 不再写提问卡——对话真值是消息队列与 Router 会话转录，
// 「等你回答」的真值是 pending_asks。返回的 *TaskActivity 只是内存投影
// （不落库），created 表示本次是否新建。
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

	var runID, nodeID string
	if runflowNode, err := s.tasks.RunflowNodeBySessionKey(ctx, in.TaskID, in.SessionKey); err == nil {
		runID, nodeID = runflowNode.RunID, runflowNode.NodeID
	} else if !errors.Is(err, ErrRunflowNodeNotFound) {
		return nil, false, err
	}
	body := strings.TrimSpace(in.Body)
	if body == "" {
		body = "需要你确认"
	}
	questions, err := taskQuestionPayload(in.PayloadJSON, body)
	if err != nil {
		return nil, false, err
	}
	source := PendingAskSourceSession
	if nodeID != "" {
		source = PendingAskSourceNode
	}
	hash := taskPromptHash(in.SessionKey, in.ToolUseID)
	asks := NewPendingAskStore(s.tasks.db)

	// 重放先查：同一 tool call 已有待办（含已答/已收口）就幂等返回，不再重建。
	if existing, err := asks.GetPendingAskByToolCall(ctx, in.SessionKey, in.ToolUseID); err == nil {
		return projectTaskQuestion(task.ID, task.RootID, existing), false, nil
	} else if !errors.Is(err, ErrPendingAskNotFound) {
		return nil, false, err
	}

	ask, err := asks.CreatePendingAsk(ctx, PendingAskCreate{
		ID:         "pending-ask:" + hash,
		TaskID:     task.ID,
		RootID:     task.RootID,
		RunflowID:  runID,
		NodeID:     nodeID,
		Source:     source,
		Kind:       PendingAskKindQuestion,
		SessionKey: in.SessionKey,
		ToolCallID: in.ToolUseID,
		OriginNode: nodeID,
		Questions:  questions,
		DecisionID: "task-question:" + hash,
	})
	if err != nil {
		if errors.Is(err, ErrPendingAskExists) || errors.Is(err, ErrPendingAskDecisionConflict) {
			existing, lookupErr := asks.GetPendingAskByToolCall(ctx, in.SessionKey, in.ToolUseID)
			if lookupErr != nil {
				return nil, false, lookupErr
			}
			return projectTaskQuestion(task.ID, task.RootID, existing), false, nil
		}
		return nil, false, err
	}
	// 同一会话里更早的等待待办此刻已经不可能被回答：Agent 用新的 tool_use_id
	// 重问了一次，旧待办既不会被幂等命中也不会被任何收尾路径碰到。而前端锁
	// 输入框读的是**最早**那条等待待办 —— 留着它，用户答完新卡之后界面照样
	// 卡死（现场 #104）。
	if _, err := asks.EndOpenSessionQuestionAsksExceptToolCall(ctx, in.SessionKey, in.ToolUseID, supersededByNewerQuestion); err != nil {
		// 收口失败不影响新待办本身：下一张进来时还会再扫一次。
		log.Printf("[mindfs/questions] supersede older asks in %s: %v", in.SessionKey, err)
	}
	s.notifyTaskCard(ctx, task.ID)
	return projectTaskQuestion(task.ID, task.RootID, ask), true, nil
}

// supersededByNewerQuestion 是旧等待待办被收口时写给用户的说明。
const supersededByNewerQuestion = "已被更新的提问取代"

// taskQuestionPayload 解析提问载荷；解析不出结构化问题时，用摘要兜底成一条
// 可自由作答的问题，保证统一回答入口始终能收口。
func taskQuestionPayload(payloadJSON, body string) ([]PendingAskQuestion, error) {
	trimmed := strings.TrimSpace(payloadJSON)
	if trimmed != "" {
		questions, err := PendingAskQuestionsFromTaskPayload(trimmed)
		if err == nil && len(questions) > 0 {
			return questions, nil
		}
	}
	return []PendingAskQuestion{{ID: "q_0", Question: body, AllowFreeText: true}}, nil
}

// taskPromptHash 用 64 位稳定哈希做待办主键。不能截短 session/tool id：
// 同一会话里连续的 tool_use_id 前缀高度相似，截断会撞卡。
func taskPromptHash(sessionKey, toolUseID string) string {
	sum := sha256.Sum256([]byte(sessionKey + "\x00" + toolUseID))
	return hex.EncodeToString(sum[:8])
}

// MarkTaskQuestionAnswered 把会话侧的提问结果写回统一待办：仍 pending 的记录
// 由这里领取并确认 delivered；usecase 已领取（answering）的留给持有 claim
// token 的调用方确认；已 delivered 幂等。空答案只表示会话先收口
// （tool_call_update complete），待办保持 pending 等迟到答案或回合收口。
//
// 会话查看器和任务对话都走这里；返回的 *TaskActivity 是内存投影（不落库）。
func (s *ActivityService) MarkTaskQuestionAnswered(ctx context.Context, sessionKey, toolUseID string, answers map[string]string) (*TaskActivity, bool, error) {
	if s == nil || s.tasks == nil {
		return nil, false, errors.New("activity service task store required")
	}
	sessionKey = strings.TrimSpace(sessionKey)
	toolUseID = strings.TrimSpace(toolUseID)
	if sessionKey == "" || toolUseID == "" {
		return nil, false, errors.New("session key and tool use id required")
	}
	asks := NewPendingAskStore(s.tasks.db)
	ask, err := asks.GetPendingAskByToolCall(ctx, sessionKey, toolUseID)
	if errors.Is(err, ErrPendingAskNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	changed := s.markTaskQuestionPendingAskAnswered(ctx, sessionKey, toolUseID, answers)
	if changed {
		// 提问收口就是任务卡「等你回答」徽标退场的时刻；活动更新只喂对话流，
		// 看板卡片要等 task.updated 才会重拉（用户反馈 2026-12-11）。
		s.notifyTaskCard(ctx, ask.TaskID)
	}
	return projectTaskQuestion(ask.TaskID, ask.RootID, ask), changed, nil
}

// CloseOpenTaskQuestions 收口某会话里所有仍开放的问题待办（cancelled）。
//
// 触发点是回合终结和提问工具失败（failed/cancelled）。任务对话在存在等待
// 待办时挡住输入框，所以一条已经不可能回答的待办必须退出等待态，否则用户
// 既答不了也发不了新消息。只动开放态；已 delivered 的不受影响。返回收口数。
func (s *ActivityService) CloseOpenTaskQuestions(ctx context.Context, sessionKey, reason string) (int, error) {
	if s == nil || s.tasks == nil {
		return 0, errors.New("activity service task store required")
	}
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return 0, nil
	}
	asks := NewPendingAskStore(s.tasks.db)
	open, err := asks.ListOpenPendingAsks(ctx, PendingAskFilter{SessionKey: sessionKey, Kind: PendingAskKindQuestion})
	if err != nil {
		return 0, err
	}
	reason = strings.TrimSpace(reason)
	closed, err := asks.EndOpenNodeQuestionAsksForSession(ctx, sessionKey, reason)
	if err != nil {
		log.Printf("[mindfs/questions] close pending asks in %s: %v", sessionKey, err)
		return 0, err
	}
	// 待办收口了，任务卡上的等待徽标也必须退场；不能等下一次别的事件。
	touched := map[string]struct{}{}
	for _, ask := range open {
		if ask.TaskID != "" {
			touched[ask.TaskID] = struct{}{}
		}
	}
	for taskID := range touched {
		s.notifyTaskCard(ctx, taskID)
	}
	return int(closed), nil
}

// projectTaskQuestion 把待办投影成旧调用方熟悉的 *TaskActivity 形状（纯内存，
// 不落库）：ID 保持待办主键，状态映射到提问卡语义。
func projectTaskQuestion(taskID, rootID string, ask PendingAsk) *TaskActivity {
	activity := &TaskActivity{
		ID:            ask.ID,
		TaskID:        taskID,
		RootID:        rootID,
		Type:          ActivityTypeQuestion,
		Author:        "agent",
		Role:          RoleAgent,
		SessionKey:    ask.SessionKey,
		ToolUseID:     ask.ToolCallID,
		RunID:         ask.RunflowID,
		RunflowNodeID: ask.NodeID,
		CreatedAt:     ask.CreatedAt,
		UpdatedAt:     ask.UpdatedAt,
	}
	if len(ask.Questions) > 0 {
		activity.Body = strings.TrimSpace(ask.Questions[0].Question)
	}
	switch ask.Status {
	case PendingAskStatusDelivered, PendingAskStatusApproved, PendingAskStatusExecuted:
		activity.Status = ActivityStatusCompleted
	case PendingAskStatusCancelled, PendingAskStatusExpired, PendingAskStatusInvalidated,
		PendingAskStatusRejected, PendingAskStatusFailed:
		activity.Status = ActivityStatusCancelled
	default:
		activity.Status = ActivityStatusWaitingUser
	}
	return activity
}
