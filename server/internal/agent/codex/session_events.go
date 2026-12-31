package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	types "mindfs/server/internal/agent/types"

	codexsdk "github.com/fanwenlin/codex-go-sdk/codex"
	codextypes "github.com/fanwenlin/codex-go-sdk/types"
)

// streamOutcome 是一轮事件流结束时的结论。
//
// TurnCompleted：见到了 turn.completed。**通道关闭 ≠ 回合成功** —— 进程中途死亡时
// 通道同样会关闭，旧实现直接 `return nil` 会把「中途死掉」当成功上报（与 Claude 侧
// failPendingTurns 的处理不对称）。
//
// CompactionCompleted：见过 completed 的 contextCompaction 条目。codex 的 `/compact`
// 回合在协议上**只**以这条通知收尾（SDK 的 runCompact 收到它就返回，不会再有
// turn.completed），所以它是一条独立的「这一轮已经干完了」的证据，不能与
// TurnCompleted 合并成一个 bool。
type streamOutcome struct {
	TurnCompleted       bool
	CompactionCompleted bool
}

// handleStreamedEvents 消费一轮的事件流。调用方 SendMessage 据此判定：通道关闭但
// 既没见过 TurnCompleted、也没完成过压缩 ⇒ 返回错误。长连接订阅
// （SubscribeThreadEvents）不要求 TurnCompleted，忽略返回值即可。
func (s *session) handleStreamedEvents(events <-chan codexsdk.ThreadEvent) (streamOutcome, error) {
	return s.handleTurnEvents(context.Background(), events)
}

func (s *session) handleTurnEvents(ctx context.Context, events <-chan codexsdk.ThreadEvent) (streamOutcome, error) {
	var pending *asyncAsk
	defer func() { s.closeAsyncAsk(pending) }()
	seen := make(map[string]bool)
	textByID := map[string]string{}
	completed := map[string]bool{}
	anonymous := 0
	messageID := func(msg *codexsdk.AgentMessageItem) *codexsdk.AgentMessageItem {
		if msg.ID != "" {
			return msg
		}
		copy := *msg
		copy.ID = fmt.Sprintf("\x00anonymous-%d", anonymous)
		return &copy
	}
	var outcome streamOutcome
	var first codexsdk.ThreadEvent
	for {
		event := first
		first = nil
		if event == nil {
			var answers <-chan asyncReply
			if pending != nil {
				answers = pending.answer
			}
			select {
			case reply := <-answers:
				if err := s.steerAnswer(ctx, pending, reply); err != nil {
					reply.ack <- err
					continue
				}
				s.finishAsyncAnswer(pending, reply)
				pending = nil
				continue
			case <-ctx.Done():
				return outcome, ctx.Err()
			case next, ok := <-events:
				if !ok {
					return outcome, nil
				}
				event = next
			}
		}
		raw, _ := json.Marshal(event)
		switch e := event.(type) {
		case *codexsdk.ThreadStartedEvent:
			s.setThreadID(e.ThreadId)
		case *codexsdk.TurnStartedEvent:
			continue
		case *codexsdk.ThreadGoalUpdatedEvent:
			s.setThreadID(e.ThreadID)
			continue
		case *codexsdk.ThreadGoalClearedEvent:
			s.setThreadID(e.ThreadID)
			continue
		case *codexsdk.TurnDiffUpdatedEvent:
			continue
		case *codexsdk.ItemStartedEvent:
			s.logRawToolItem(e.Item)
			if s.emitThoughtStart(e.Item) {
				continue
			}
			if _, ok := e.Item.(*codexsdk.AgentMessageItem); ok {
				continue
			}
			if s.handleNonToolItem(e.Item, true) {
				continue
			}
			if toolCall, ok := mapToolItem(e.Item, true); ok {
				s.emit(types.Event{Type: types.EventTypeToolCall, SessionID: s.SessionID(), Data: toolCall})
				continue
			}
			logUnhandledEvent(s.sessionKey, "item.started", raw)
		case *codexsdk.ItemUpdatedEvent:
			if s.handleCompactItem(e.Item, false) {
				continue
			}
			s.logRawToolItem(e.Item)
			if s.emitThoughtStart(e.Item) {
				continue
			}
			if toolCall, ok := mapToolItem(e.Item, false); ok {
				s.emit(types.Event{Type: types.EventTypeToolUpdate, SessionID: s.SessionID(), Data: toolCall})
				continue
			}
			if s.handleNonToolItem(e.Item, false) {
				continue
			}
			msg, ok := e.Item.(*codexsdk.AgentMessageItem)
			if !ok {
				logUnhandledEvent(s.sessionKey, "item.updated", raw)
				continue
			}
			msg = messageID(msg)
			if !completed[msg.ID] {
				s.emitMessageDelta(msg, textByID)
			}
		case *codexsdk.ItemCompletedEvent:
			s.logRawToolItem(e.Item)
			if toolCall, ok := mapToolItem(e.Item, false); ok {
				s.emit(types.Event{Type: types.EventTypeToolUpdate, SessionID: s.SessionID(), Data: toolCall})
				continue
			}
			if s.handleNonToolItem(e.Item, false) {
				if isContextCompactionItem(e.Item) {
					outcome.CompactionCompleted = true
				}
				continue
			}
			msg, ok := e.Item.(*codexsdk.AgentMessageItem)
			if ok {
				anonymousMessage := msg.ID == ""
				msg = messageID(msg)
				if !completed[msg.ID] {
					s.emitMessageDelta(msg, textByID)
					completed[msg.ID] = true
				}
				if anonymousMessage {
					anonymous++
				}
				continue
			}
			if thought, ok := e.Item.(*codexsdk.ReasoningItem); ok {
				summary := strings.TrimSpace(strings.Join(thought.Summary, "\n"))
				if summary != "" {
					s.emit(types.Event{Type: types.EventTypeThoughtChunk, SessionID: s.SessionID(), Data: types.ThoughtChunk{Content: summary}})
				}
				continue
			}
			logUnhandledEvent(s.sessionKey, "item.completed", raw)
		case *codexsdk.TurnCompletedEvent:
			s.endChatSteer(ctx)
			if pending != nil {
				next, stream, err := s.resumeAfterAsk(ctx, pending)
				if err != nil {
					return outcome, err
				}
				pending = nil
				first, events = next, stream
				continue
			}
			outcome.TurnCompleted = true
			s.updateThreadIDFromThread()
			log.Printf("[agent/codex] output.done session=%s", s.sessionKey)
			contextWindow, _ := s.ContextWindow(context.Background())
			tokenUsage := codexTokenUsage(e.Usage)
			s.emit(types.Event{
				Type:      types.EventTypeMessageDone,
				SessionID: s.SessionID(),
				Data:      types.MessageDone{ContextWindow: contextWindow, TokenUsage: tokenUsage},
			})
		case *codexsdk.TurnFailedEvent:
			s.endChatSteer(ctx)
			log.Printf("[agent/codex] send.error session=%s err=%s", s.sessionKey, e.Error.Message)
			return outcome, errors.New("codex turn failed: " + e.Error.Message)
		case *codexsdk.ThreadErrorEvent:
			s.endChatSteer(ctx)
			log.Printf("[agent/codex] send.error session=%s err=%s", s.sessionKey, e.Message)
			return outcome, errors.New("codex thread error: " + e.Message)
		case *codexsdk.RawEvent:
			if e.Type == asyncAskEvent {
				var req codexsdk.AskUserRequest
				if err := json.Unmarshal(e.Raw, &req); err != nil {
					return outcome, err
				}
				if req.ThreadID != s.SessionID() || seen[req.ItemID] {
					continue
				}
				seen[req.ItemID] = true
				s.closeAsyncAsk(pending)
				pending = s.openAsyncAsk(req)
				continue
			}
			if s.handleRawEvent(e) {
				continue
			}
			logUnhandledEvent(s.sessionKey, "raw_event", raw)
		default:
			logUnhandledEvent(s.sessionKey, "event", raw)
		}
	}
}

// isContextCompactionItem 判断条目是否是压缩条目。三种 wire 形态（compacted item、
// unknown/typed contextCompaction）都由 handleCompactItem 按阶段处理。
func isContextCompactionItem(item codexsdk.ThreadItem) bool {
	if item == nil {
		return false
	}
	if _, ok := item.(*codexsdk.CompactedItem); ok {
		return true
	}
	return item.GetType() == "contextCompaction"
}

// emitCompact reports a compaction to the UI and to the pool's cold-fold hook.
// The three event shapes that carry one all go through here so none of them can
// forget the hook; a session opened without it still emits its normal event.
func (s *session) emitCompact(notice types.CompactNotice) {
	s.mu.Lock()
	s.contextWindow.TotalTokens = 0
	s.mu.Unlock()
	s.resetWindowObservation()
	s.emit(types.Event{Type: types.EventTypeCompact, SessionID: s.SessionID(), Data: notice})
	if s.onCompact != nil {
		s.onCompact(s.SessionID())
	}
}

// handleCompactItem uses the outer event phase as the completion authority.
func (s *session) handleCompactItem(item codexsdk.ThreadItem, completed bool) bool {
	if !isContextCompactionItem(item) {
		return false
	}
	var notice types.CompactNotice
	switch v := item.(type) {
	case *codexsdk.CompactedItem:
		notice = types.CompactNotice{ID: v.ID, Summary: v.Summary}
	case *codextypes.UnknownItem:
		notice = parseUnknownContextCompaction(v.Raw)
	}
	if completed {
		notice.Status = "complete"
		s.emitCompact(notice)
	} else if notice.ID != "" {
		notice.Status = "running"
		s.emit(types.Event{Type: types.EventTypeCompact, SessionID: s.SessionID(), Data: notice})
	}
	return true
}

// emitThoughtStart 报告「推理已经开始」，让上层把思考块锚在真实位置。
//
// 为什么不能等 item.completed：Codex 的 reasoning summary 要到条目完成时才完整。
// SDK 把流式 item/reasoning/summaryTextDelta 累积进 item 的 text 字段
// （app_server_exec.go 的 applyTextDelta），而 typed ReasoningItem 只解析 summary，
// 所以 item.updated 到手时 Summary 为空。等 completed 再发 ThoughtChunk，正文早已
// 流完，思考会被锚到正文末尾（实测 line=93/93，前端于是把整块思考画在答案之后）。
// 这里只借 started/updated 的**时序**，不读内容：内容仍由 completed 提供。
func (s *session) emitThoughtStart(item codexsdk.ThreadItem) bool {
	reasoning, ok := item.(*codexsdk.ReasoningItem)
	if !ok {
		return false
	}
	s.emit(types.Event{
		Type:      types.EventTypeThoughtChunk,
		SessionID: s.SessionID(),
		Data:      types.ThoughtChunk{ID: reasoning.ID, Start: true},
	})
	return true
}

func (s *session) handleNonToolItem(item codexsdk.ThreadItem, started bool) bool {
	if s.handleCompactItem(item, !started) {
		return true
	}
	switch v := item.(type) {
	case *codexsdk.ReasoningItem:
		if started {
			return true
		}
		summary := strings.TrimSpace(strings.Join(v.Summary, "\n"))
		if summary != "" {
			s.emit(types.Event{Type: types.EventTypeThoughtChunk, SessionID: s.SessionID(), Data: types.ThoughtChunk{ID: v.ID, Content: summary}})
		}
		return true
	case *codexsdk.TodoListItem:
		items := make([]types.TodoItem, 0, len(v.Items))
		for _, item := range v.Items {
			content := strings.TrimSpace(item.Text)
			if content == "" {
				continue
			}
			status := "pending"
			if item.Completed {
				status = "completed"
			}
			items = append(items, types.TodoItem{Content: content, Status: status})
		}
		s.emit(types.Event{Type: types.EventTypeTodoUpdate, SessionID: s.SessionID(), Data: types.TodoUpdate{Items: items}})
		return true
	case *codextypes.UnknownItem:
		switch v.GetType() {
		case "plan":
			plan, ok := parseUnknownPlan(v.Raw)
			if ok {
				s.emit(types.Event{Type: types.EventTypePlanUpdate, SessionID: s.SessionID(), Data: plan})
			}
			return true
		}
		return false
	default:
		switch item.GetType() {
		case "plan":
			return true
		}
		return false
	}
}
