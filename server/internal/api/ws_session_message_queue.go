package api

import (
	"context"
	"strings"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/session"
)

func (h *WSHandler) startNextQueuedSessionMessage(rootID, key string) {
	if h == nil || h.AppContext == nil || rootID == "" || key == "" {
		return
	}
	streamHub := h.AppContext.GetSessionStreamHub()
	item, queue, ok := streamHub.PopQueuedSessionMessage(key, "")
	if !ok {
		return
	}
	streamHub.BroadcastSessionQueueUpdated(rootID, key, queue)
	sessionType := session.TypeChat
	sessionName := ""
	shell := ""
	runtimeRootPath := ""
	uc := &usecase.Service{Registry: h.AppContext}
	if current, _, err := uc.GetSession(context.Background(), usecase.GetSessionInput{RootID: rootID, Key: key}); err == nil && current != nil {
		sessionType = current.Type
		sessionName = current.Name
		shell = current.Shell
		runtimeRootPath = sessionRuntimeRootPath(current)
	}
	go h.runSessionMessage(sessionMessageJob{
		RootID:          rootID,
		RuntimeRootPath: runtimeRootPath,
		Key:             key,
		SessionType:     sessionType,
		SessionName:     sessionName,
		Shell:           shell,
		User:            item.PendingUserMessage,
		RequestID:       item.ID,
		ClientCtx:       item.ClientCtx,
		Queued:          true,
		webChat:         item.webChat,
		Sender:          item.PendingUserMessage.Sender,
	})
}

// sessionRuntimeRootPath 只是 usecase 判据的别名。两处各写一份时，队列里的续跑
// 可能用主 checkout，而状态面板 / repoint 用工作树 —— 同一会话两个目录。
func sessionRuntimeRootPath(current *session.Session) string {
	return session.RuntimeRootPath(current)
}

func (h *WSHandler) sessionMessageContext() (context.Context, context.CancelFunc) {
	parentCtx := context.Background()
	if h != nil && h.AppContext != nil {
		if agentPool := h.AppContext.GetAgentPool(); agentPool != nil {
			parentCtx = agentPool.Context()
		}
	}
	return context.WithCancel(parentCtx)
}

func updateToEvent(update agenttypes.Event) *StreamEvent {
	switch update.Type {
	case agenttypes.EventTypeMessageCorrection:
		if c, ok := update.Data.(agenttypes.MessageCorrection); ok {
			return &StreamEvent{Type: string(update.Type), Data: c}
		}
	case agenttypes.EventTypeMessageChunk:
		if chunk, ok := update.Data.(agenttypes.MessageChunk); ok {
			return &StreamEvent{Type: "message_chunk", Data: chunk}
		}
	case agenttypes.EventTypeThoughtChunk:
		if chunk, ok := update.Data.(agenttypes.ThoughtChunk); ok {
			if chunk.Start {
				// 内部时序信号（推理开始、尚无内容），只供 usecase 锚定位置。
				// 放进 WS 会先画出一个空思考块。
				return nil
			}
			return &StreamEvent{Type: "thought_chunk", Data: chunk}
		}
	case agenttypes.EventTypeToolCall:
		if tc, ok := update.Data.(agenttypes.ToolCall); ok {
			return &StreamEvent{Type: "tool_call", Data: tc}
		}
	case agenttypes.EventTypeToolUpdate:
		if tu, ok := update.Data.(agenttypes.ToolCall); ok {
			return &StreamEvent{Type: "tool_call_update", Data: tu}
		}
	case agenttypes.EventTypeTodoUpdate:
		if todo, ok := update.Data.(agenttypes.TodoUpdate); ok {
			return &StreamEvent{Type: "todo_update", Data: todo}
		}
	case agenttypes.EventTypePlanUpdate:
		if plan, ok := update.Data.(agenttypes.PlanUpdate); ok {
			return &StreamEvent{Type: "plan_update", Data: plan}
		}
	case agenttypes.EventTypeCompact:
		if compact, ok := update.Data.(agenttypes.CompactNotice); ok {
			return &StreamEvent{Type: "compact_notice", Data: compact}
		}
	case agenttypes.EventTypeLogin:
		if login, ok := update.Data.(agenttypes.LoginNotice); ok {
			return &StreamEvent{Type: "login_notice", Data: login}
		}
	case agenttypes.EventTypeMessageDone:
		if done, ok := update.Data.(agenttypes.MessageDone); ok {
			return &StreamEvent{Type: "message_done", Data: done}
		}
		return &StreamEvent{Type: "message_done", Data: agenttypes.MessageDone{}}
	case agenttypes.EventTypeRecovery:
		if recovery, ok := update.Data.(agenttypes.RecoveryStatus); ok {
			return &StreamEvent{Type: "recovery", Data: recovery}
		}
		return &StreamEvent{Type: "recovery", Data: agenttypes.RecoveryStatus{}}
	}
	return nil
}

// noteAskUserForIdleWatch 把 ask_user 的状态同步给回合空闲看门狗。
// running/pending/in_progress 表示在等用户回答，其余状态（含 complete/failed）
// 表示这一问已经收口，看门狗可以恢复按空闲计时。
func noteAskUserForIdleWatch(tracker *turnUpdateTracker, update agenttypes.Event) {
	if update.Type != agenttypes.EventTypeToolCall && update.Type != agenttypes.EventTypeToolUpdate {
		return
	}
	tc, ok := update.Data.(agenttypes.ToolCall)
	if !ok || tc.Kind != agenttypes.ToolKindAskUser {
		return
	}
	switch strings.ToLower(strings.TrimSpace(tc.Status)) {
	case "running", "pending", "in_progress":
		tracker.SetWaitingForUser(true)
	default:
		tracker.SetWaitingForUser(false)
	}
}
