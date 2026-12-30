package api

import (
	"context"
	"log"
	"strconv"
	"strings"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/channels/feishu"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/notify"
	"mindfs/server/internal/session"
)

// notifyTaskTerminal 在看板任务进入成功/失败/取消时发「任务完成」类提醒。
//
// 任务会话的普通回合仍按「会话完成」提醒（它确实结束了一轮对话）；这里的终态行
// 是额外的、只针对看板任务的「任务完成 / 任务失败 / 任务已取消」提醒。
func (s *AppContext) notifyTaskTerminal(rootID string, detail kanban.TaskDetail) {
	if s == nil {
		return
	}
	task := detail.Task
	status := strings.TrimSpace(task.Status)
	s.mu.Lock()
	if s.taskTerminalNotified == nil {
		s.taskTerminalNotified = make(map[string]string)
	}
	if s.taskTerminalNotified[task.ID] == status {
		s.mu.Unlock()
		return
	}
	s.taskTerminalNotified[task.ID] = status
	s.mu.Unlock()
	if status != kanban.StatusSuccess && status != kanban.StatusCancelled {
		return
	}

	taskTitle := strings.TrimSpace(task.Name)
	if taskTitle == "" && task.TaskNumber > 0 {
		taskTitle = "任务 #" + strconv.Itoa(task.TaskNumber)
	}
	if taskTitle == "" {
		taskTitle = task.ID
	}
	payload := notify.BuildTaskPayload(notify.TaskNotification{
		RootID:     rootID,
		TaskID:     task.ID,
		TaskTitle:  taskTitle,
		SessionKey: task.MainSessionKey,
		Status:     status,
		Summary:    task.ResultSummary,
	})
	if payload.Type != "" {
		s.notifyPayload(context.Background(), payload.Tag, payload)
	}
	s.GetSessionStreamHub().BroadcastTaskCompletion(rootID, task.ID, taskTitle, status, task.ResultSummary)
}

func (s *AppContext) notifySessionDone(rootID, sessionKey, requestID string, pending PendingSessionSnapshot) {
	if s == nil {
		return
	}
	if !shouldNotifySessionDone(requestID, pending) {
		return
	}
	rootTitle := s.rootTitle(rootID)
	sessionTitle := strings.TrimSpace(pending.SessionTitle)
	if sessionTitle == "" {
		sessionTitle = s.sessionTitle(rootID, sessionKey)
	}
	summary := strings.TrimSpace(pending.Summary)
	eventID := strings.TrimSpace(requestID)
	if eventID == "" {
		eventID = "session.done:" + rootID + ":" + sessionKey + ":" + pending.UpdatedAt.Format(time.RFC3339Nano)
	}
	payload := notify.BuildSessionPayload(notify.SessionNotification{
		Type:         "session.done",
		RootID:       rootID,
		RootTitle:    rootTitle,
		SessionKey:   sessionKey,
		SessionTitle: sessionTitle,
		Summary:      summary,
		EventID:      eventID,
		TaskSession:  pending.TaskSession,
	})
	s.notifyPayload(context.Background(), eventID, payload)
}

// shouldNotifySessionDone 决定这一轮结束要不要对外推「完成」。
//
//   - scheduled: 开头的 requestID 是定时任务自己跑的轮次，不推（定时任务有自己的通知）。
//   - 子会话（Task 子代理 / 看板节点 attach）跑完不推：父会话那一轮还在跑，用户要的是
//     「活干完了」，不是「其中一个子任务回来了」。子会话的 ask_user 走 apply 路径，不受影响。
//   - SilentCompletion 是「任务内部的一步」（工作流节点回合）：它跑在一条正常会话里，
//     但对用户来说任务还没收尾，中间步骤不该各弹一条「完成」。
func shouldNotifySessionDone(requestID string, pending PendingSessionSnapshot) bool {
	if strings.HasPrefix(strings.TrimSpace(requestID), "scheduled:") {
		return false
	}
	return !pending.SubSession && !pending.SilentCompletion
}

func (s *AppContext) notifyAskUserIfNeeded(rootID, sessionKey string, event *StreamEvent) {
	if s == nil || event == nil || event.Type != string(agenttypes.EventTypeToolCall) {
		return
	}
	toolCall, ok := event.Data.(agenttypes.ToolCall)
	if !ok || toolCall.Kind != agenttypes.ToolKindAskUser {
		return
	}
	_, taskSession := s.sessionTurnOrigin(rootID, sessionKey)
	payload := notify.BuildSessionPayload(notify.SessionNotification{
		Type:         "session.ask_user",
		RootID:       rootID,
		RootTitle:    s.rootTitle(rootID),
		SessionKey:   sessionKey,
		SessionTitle: s.sessionTitle(rootID, sessionKey),
		Summary:      askUserSummary(toolCall),
		EventID:      "session.ask_user:" + rootID + ":" + sessionKey + ":" + toolCall.CallID,
		TaskSession:  taskSession,
	})
	s.notifyPayload(context.Background(), notify.EventID(payload), payload)
}

// askUserStreamEvent 从流事件里认出 ask_user 的生命周期节点：awaiting=true 是「提问
// 刚刚发出」，false 是「提问已答完」。两个消费者（看板任务的 aux 标记、会话空心灯）
// 共用它 —— 判据复制两份的话，"一个改对了另一个还是死的"必然再发生一次。
//
// ⚠️ event.Type 是 **StreamEvent** 的类型（updateToEvent 的产物），不是
// agenttypes.EventType：同一个 tool_update 在流里叫 "tool_call_update"。早先这里按
// agenttypes.EventTypeToolUpdate（"tool_update"）比较，分支永远不匹配 —— 任务卡上的
// ask_user_waiting 只置位、清位是死代码。
func askUserStreamEvent(event *StreamEvent) (callID string, awaiting bool, ok bool) {
	if event == nil {
		return "", false, false
	}
	switch event.Type {
	case "tool_call":
		toolCall, isToolCall := event.Data.(agenttypes.ToolCall)
		if !isToolCall || toolCall.Kind != agenttypes.ToolKindAskUser {
			return "", false, false
		}
		return toolCall.CallID, true, true
	case "tool_call_update":
		toolCall, isToolCall := event.Data.(agenttypes.ToolCall)
		if !isToolCall || toolCall.Kind != agenttypes.ToolKindAskUser || !askUserToolStatusClosed(toolCall.Status) {
			return "", false, false
		}
		return toolCall.CallID, false, true
	}
	return "", false, false
}

// askUserToolStatusClosed 判断 tool_call_update 是否已经把这次提问收口。
// complete 是正常答完；failed/cancelled 是取消或失败 —— 它们同样不再等待用户。
// 只认 complete 会让「等你回答」徽标与任务提问卡在取消后永久残留。
func askUserToolStatusClosed(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "complete", "completed", "failed", "cancelled", "canceled", "error":
		return true
	}
	return false
}

// askUserToolStatusAnswered 区分「正常答完」与「取消/失败」：只有前者能把
// 任务提问卡收成 completed；后者由调用方按 cancelled 收口。
func askUserToolStatusAnswered(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "complete", "completed":
		return true
	}
	return false
}

func (s *AppContext) notifyScheduled(rootID, taskID, taskName, sessionKey, summary, message string, success bool) {
	if s == nil {
		return
	}
	if strings.TrimSpace(summary) == "" && success {
		summary = s.sessionSummary(rootID, sessionKey)
	}
	eventID := "scheduled:" + rootID + ":" + taskID + ":" + time.Now().UTC().Format(time.RFC3339Nano)
	payload := notify.BuildScheduledPayload(notify.ScheduledNotification{
		RootID:     rootID,
		RootTitle:  s.rootTitle(rootID),
		TaskID:     taskID,
		TaskName:   taskName,
		SessionKey: sessionKey,
		Summary:    summary,
		Error:      message,
		Success:    success,
		EventID:    eventID,
	})
	s.notifyPayload(context.Background(), eventID, payload)
	if !success {
		s.notifyFeishuScheduled(rootID, taskID, taskName, summary, message, false)
	}
}

// notifyFeishuScheduled 把定时任务的一次结果推成一张飞书 notice 卡片。
//
// 与看板卡片前缀（notice-）刻意不同：同一个任务既可能因定时任务发出结果，
// 也可能因状态翻转发出通知，ID 撞上会被卡片去重静默吞掉一张。
func (s *AppContext) notifyFeishuScheduled(rootID, taskID, taskName, summary, message string, success bool) {
	if s == nil || s.Feishu == nil {
		return
	}
	status := "failed"
	body := strings.TrimSpace(message)
	if success {
		status = "succeeded"
		body = strings.TrimSpace(summary)
	}
	cardID := "scheduled-" + taskID + "-" + status + "-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := s.Feishu.Notify(context.Background(), feishu.Notice{
		CardID:    cardID,
		Kind:      feishu.KindNotice,
		RootID:    rootID,
		TaskID:    taskID,
		TaskTitle: taskName,
		Status:    status,
		Summary:   body,
	}); err != nil {
		log.Printf("[feishu] 定时任务卡片入队失败 task=%s err=%v", taskID, err)
	}
}

func shouldNotifyExternally(payload notify.Payload) bool {
	switch strings.TrimSpace(payload.Type) {
	case "session.done", "task.done", "task.cancelled", "scheduled.done":
		return false
	default:
		return true
	}
}

func (s *AppContext) notifyPayload(ctx context.Context, eventID string, payload notify.Payload) {
	if s == nil || !shouldNotifyExternally(payload) {
		return
	}
	// worker 上没有 VAPID 密钥（Enabled=false），但有中继地址：NotifyPayload 自己判断
	// 「本地能发 / 能中继 / 都不行」，所以这里不按 Enabled 预筛，否则 worker 的通知
	// 永远到不了控制节点。
	if s.WebPush != nil && (s.WebPush.Enabled() || s.WebPush.RelayEnabled()) {
		s.WebPush.NotifyPayload(ctx, eventID, payload)
	}
	if s.Notify != nil && s.Notify.Enabled() {
		s.Notify.NotifyPayload(ctx, payload)
	}
}

func (s *AppContext) rootTitle(rootID string) string {
	if s == nil || s.Dirs == nil {
		return strings.TrimSpace(rootID)
	}
	root, ok := s.Dirs.Get(rootID)
	if !ok {
		return strings.TrimSpace(rootID)
	}
	return firstNonBlank(root.EffectiveName(), root.Name, root.ID)
}

func (s *AppContext) sessionTitle(rootID, sessionKey string) string {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" {
		return ""
	}
	manager, err := s.GetSessionManager(rootID)
	if err != nil {
		return ""
	}
	sess, err := manager.Get(context.Background(), sessionKey, 0)
	if err != nil || sess == nil {
		return ""
	}
	return strings.TrimSpace(sess.Name)
}

func (s *AppContext) sessionSummary(rootID, sessionKey string) string {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" {
		return ""
	}
	manager, err := s.GetSessionManager(rootID)
	if err != nil {
		return ""
	}
	sess, err := manager.Get(context.Background(), sessionKey, 0)
	if err != nil || sess == nil || len(sess.Exchanges) == 0 {
		return ""
	}
	for i := len(sess.Exchanges) - 1; i >= 0; i-- {
		if strings.TrimSpace(sess.Exchanges[i].Role) != "assistant" {
			continue
		}
		// 正文已搬去块流（S2d-2）：取该轮所有 text 块按 pos 顺序拼起来。
		// 只读一个 seq 的窗口，不整会话全量读 —— 那是通知链路，不是渲染链路。
		blocks, err := manager.GetBlocksWindow(context.Background(), sessionKey, map[int]bool{sess.Exchanges[i].Seq: true})
		if err != nil {
			return ""
		}
		var parts []string
		for _, block := range blocks {
			if block.Type != session.BlockTypeText {
				continue
			}
			if text := strings.TrimSpace(block.Text); text != "" {
				parts = append(parts, text)
			}
		}
		return lastRunes(strings.Join(parts, "\n"), notify.BodyMaxRunes)
	}
	return ""
}

func askUserSummary(toolCall agenttypes.ToolCall) string {
	if len(toolCall.Content) > 0 {
		for _, item := range toolCall.Content {
			if strings.TrimSpace(item.Text) != "" {
				return strings.TrimSpace(item.Text)
			}
		}
	}
	if toolCall.Meta != nil {
		if questions, ok := toolCall.Meta["questions"].([]agenttypes.AskUserQuestionItem); ok && len(questions) > 0 {
			return strings.TrimSpace(questions[0].Question)
		}
		if input := strings.TrimSpace(stringMetaValue(toolCall.Meta, "input")); input != "" {
			return "需要确认：" + notify.PlainText(input, notify.BodyMaxRunes)
		}
	}
	return "需要你继续输入"
}

func stringMetaValue(meta map[string]any, key string) string {
	if meta == nil {
		return ""
	}
	value, _ := meta[key].(string)
	return strings.TrimSpace(value)
}

func firstNonBlank(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
