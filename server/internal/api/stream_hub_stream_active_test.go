package api

import (
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

// A：回合边界之后仍在吐流的会话必须出现在 /api/replying-sessions 里。
//
// 根因：后台事件经 BroadcastSessionStream → AppendReplyEvent 惰性重建条目时
// RootID 为空、Active=false，ListReplyingSessions 的 blank(RootID) 与
// !Active && !AwaitingAnswer 两道闸门都会把它跳过。客户端 5s 旁路轮询据此
// 每轮把仍在出流的会话判成「刚完成」→ 重锚 → ready → 重放，状态条 5 秒一跳。
func TestBroadcastStreamEventWithoutTurnReportsReplying(t *testing.T) {
	hub := NewStreamHub()
	hub.BroadcastSessionStream("root-1", "sess-1", &StreamEvent{
		Type: string(agenttypes.EventTypeToolCall),
		Data: agenttypes.ToolCall{CallID: "call-1"},
	})

	items := hub.ListReplyingSessions()
	if len(items) != 1 {
		t.Fatalf("回合边界后的活事件必须上报为回复中，got %d", len(items))
	}
	if items[0].RootID != "root-1" || items[0].Status != "replying" {
		t.Fatalf("上报形状不对：%+v", items[0])
	}
	// 关键：StreamActive 不得参与 Active。Active=true 会让
	// reserveOrQueueSessionMessage 把用户新消息排进队列，而队列要等下一轮
	// EndSessionTurn 才排空 —— 流活跃恰恰没有下一轮。
	state := hub.pendingSessions["sess-1"]
	if state == nil {
		t.Fatal("pending 条目不存在")
	}
	if state.Active {
		t.Fatal("流事件不能把条目置为真实回合 Active")
	}
}

func TestStreamOnlyActiveExpiresAfterSilence(t *testing.T) {
	hub := NewStreamHub()
	hub.BroadcastSessionStream("root-1", "sess-1", &StreamEvent{
		Type:      string(agenttypes.EventTypeMessageChunk),
		Data:      agenttypes.MessageChunk{Content: "旧输出"},
		Timestamp: time.Now().Add(-StreamOnlyActiveTTL - time.Second),
	})
	if items := hub.ListReplyingSessions(); len(items) != 0 {
		t.Fatalf("静默超过 StreamOnlyActiveTTL 的僵尸流不能再上报，got %d", len(items))
	}

	hub.BroadcastSessionStream("root-1", "sess-2", &StreamEvent{
		Type:      string(agenttypes.EventTypeMessageChunk),
		Data:      agenttypes.MessageChunk{Content: "刚输出"},
		Timestamp: time.Now().Add(-StreamOnlyActiveTTL + 5*time.Second),
	})
	items := hub.ListReplyingSessions()
	if len(items) != 1 || items[0].SessionKey != "sess-2" {
		t.Fatalf("窗口内仍应上报，got %+v", items)
	}
}

func TestTerminalStreamEventClearsStreamActive(t *testing.T) {
	hub := NewStreamHub()
	hub.BroadcastSessionStream("root-1", "sess-1", &StreamEvent{
		Type: string(agenttypes.EventTypeToolCall),
		Data: agenttypes.ToolCall{CallID: "call-1"},
	})
	hub.BroadcastSessionStream("root-1", "sess-1", &StreamEvent{
		Type: string(agenttypes.EventTypeMessageDone),
		Data: agenttypes.MessageDone{},
	})
	if items := hub.ListReplyingSessions(); len(items) != 0 {
		t.Fatalf("终结帧之后不能再上报回复中，got %+v", items)
	}
}

func TestRealTurnNotDowngradedBySilence(t *testing.T) {
	hub := NewStreamHub()
	_, turnID := hub.SetPendingUserAt("root-1", "sess-1", "title", "claude", "", "", "", "", "", false, "hi",
		time.Now().Add(-time.Hour), 1)
	if turnID == "" {
		t.Fatal("SetPendingUserAt 没有返回 turnID")
	}
	// 真实回合可以长时间没有事件（长工具调用）；旧时间戳不得让它降级。
	items := hub.ListReplyingSessions()
	if len(items) != 1 || items[0].Status != "replying" {
		t.Fatalf("真实回合不按静默降级，got %+v", items)
	}
}

func TestStreamEventDoesNotQueueUserMessage(t *testing.T) {
	hub := NewStreamHub()
	hub.BroadcastSessionStream("root-1", "sess-1", &StreamEvent{
		Type: string(agenttypes.EventTypeToolCall),
		Data: agenttypes.ToolCall{CallID: "call-1"},
	})
	queue, queued := hub.reserveOrQueueSessionMessage("root-1", "sess-1", "title", QueuedUserMessage{
		PendingUserMessage: PendingUserMessage{Content: "下一条"},
	})
	if queued {
		t.Fatal("流活跃不能把用户新消息排进队列：没有下一轮 EndSessionTurn 来排空它")
	}
	if len(queue) != 0 {
		t.Fatalf("不应产生队列，got %+v", queue)
	}
}

func TestStreamEventWithoutRootDoesNotRegister(t *testing.T) {
	hub := NewStreamHub()
	hub.BroadcastSessionStream("", "sess-1", &StreamEvent{
		Type: string(agenttypes.EventTypeToolCall),
		Data: agenttypes.ToolCall{CallID: "call-1"},
	})
	if items := hub.ListReplyingSessions(); len(items) != 0 {
		t.Fatalf("没有 root 归属的事件不能上报（客户端无法落键），got %+v", items)
	}
}
