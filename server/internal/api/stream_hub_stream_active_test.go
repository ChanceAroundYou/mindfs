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

// 无登记回合但仍在出流 = 用户能看见「生成中」、停止按钮却够不着的状态。
// SessionStreamActive 就是这个状态的唯一判据；ClearStreamActivePending 是停止
// 之后收灯的落点。
func TestSessionStreamActiveWindowAndClear(t *testing.T) {
	hub := NewStreamHub()
	if hub.SessionStreamActive("") || hub.SessionStreamActive("sess-1") {
		t.Fatal("空 key / 无条目不得报流活跃")
	}
	hub.BroadcastSessionStream("root-1", "sess-1", &StreamEvent{
		Type: string(agenttypes.EventTypeToolCall),
		Data: agenttypes.ToolCall{CallID: "call-1"},
	})
	if !hub.SessionStreamActive("sess-1") {
		t.Fatal("窗口内的后台流必须报流活跃")
	}
	if !hub.ClearStreamActivePending("sess-1") {
		t.Fatal("只有流事件撑着的投影应被清除")
	}
	if hub.pendingSessions["sess-1"] != nil {
		t.Fatal("清除后条目必须消失")
	}
	if hub.SessionStreamActive("sess-1") {
		t.Fatal("清除后不得再报流活跃")
	}

	// 真实回合（Active）不能被这条清理路径删掉。
	hub.mu.Lock()
	hub.pendingSessions["sess-turn"] = &SessionPendingState{
		RootID: "root-1", Active: true, MindFSID: "turn-1", UpdatedAt: time.Now().UTC(),
	}
	hub.mu.Unlock()
	if hub.SessionStreamActive("sess-turn") {
		t.Fatal("真实回合不属于流活跃")
	}
	if hub.ClearStreamActivePending("sess-turn") {
		t.Fatal("真实回合的条目不得被流活跃清理删掉")
	}
}

func TestClearStreamActivePendingKeepsAwaitingAndQueue(t *testing.T) {
	hub := NewStreamHub()
	hub.mu.Lock()
	hub.pendingSessions["sess-await"] = &SessionPendingState{
		RootID: "root-1", StreamActive: true, AwaitingAnswer: true, UpdatedAt: time.Now().UTC(),
	}
	hub.pendingSessions["sess-queue"] = &SessionPendingState{
		RootID: "root-1", StreamActive: true, UpdatedAt: time.Now().UTC(),
		Queue: []QueuedUserMessage{{ID: "q-1"}},
	}
	hub.mu.Unlock()
	if hub.ClearStreamActivePending("sess-await") {
		t.Fatal("等待回答的条目不得被清理")
	}
	if hub.ClearStreamActivePending("sess-queue") {
		t.Fatal("带排队留言的条目不得被清理")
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

// 回合边界之后的 StreamActive 续流（事件没有 mindfs_id、回合身份已被清掉）不能被
// 当成挂载快照重放。2026-11-29 llm-deploy：回合被 idle timeout 取消并清掉 pending，
// Claude 进程继续产出的最终回答被惰性条目接住；会话在 90s 内被打开时重放这段事件，
// 客户端按 seq=0 瞬时行接住，块流里已落盘的同一段正文又画了一遍。
func TestReplayDoesNotReplayStreamActiveOnlyTail(t *testing.T) {
	hub := NewStreamHub()
	hub.BroadcastSessionStream("root-1", "sess-1", &StreamEvent{
		Type: string(agenttypes.EventTypeMessageChunk),
		Data: agenttypes.MessageChunk{Content: "已经落盘的最终回答"},
	})
	step := replayStepForTest(hub, "client-1", "sess-1")
	if len(step.events) != 0 {
		t.Fatalf("StreamActive 续流不得被重放，got %d 条事件", len(step.events))
	}
	if !step.live {
		t.Fatal("没有可重放事件时应切到 live")
	}
}

// 清掉回合后迟到的续流同样不能重新变成可重放快照（这是上面那条的真实触发序列）。
func TestReplayAfterClearedTurnIgnoresLateStreamEvents(t *testing.T) {
	hub := NewStreamHub()
	_, turnID := hub.SetPendingUserAt(
		"root-1", "sess-1", "", "claude", "os", "", "", "", "", false, "继续", time.Now().UTC(), 1,
	)
	hub.AppendReplyEvent("sess-1", StreamEvent{
		Type: string(agenttypes.EventTypeMessageChunk),
		Data: agenttypes.MessageChunk{Content: "回合内正文"},
	})
	hub.ClearSessionPending("sess-1", turnID)
	hub.BroadcastSessionStream("root-1", "sess-1", &StreamEvent{
		Type: string(agenttypes.EventTypeMessageChunk),
		Data: agenttypes.MessageChunk{Content: "回合结束后才到的最终回答"},
	})
	step := replayStepForTest(hub, "client-1", "sess-1")
	if len(step.events) != 0 {
		t.Fatalf("清回合后的迟到续流不得被重放，got %d 条事件", len(step.events))
	}
}

// 真实在途回合仍然重放，且事件带回合身份 —— 客户端靠 mindfs_id 与持久行对账。
func TestReplayKeepsTurnIdentityForActiveTurn(t *testing.T) {
	hub := NewStreamHub()
	_, turnID := hub.SetPendingUserAt(
		"root-1", "sess-1", "", "claude", "os", "", "", "", "", false, "继续", time.Now().UTC(), 1,
	)
	if turnID == "" {
		t.Fatal("SetPendingUserAt 必须返回回合身份")
	}
	hub.AppendReplyEvent("sess-1", StreamEvent{
		Type: string(agenttypes.EventTypeMessageChunk),
		Data: agenttypes.MessageChunk{Content: "流式正文"},
	})
	step := replayStepForTest(hub, "client-1", "sess-1")
	if len(step.events) != 1 {
		t.Fatalf("在途回合必须重放，got %d 条事件", len(step.events))
	}
	if step.events[0].MindFSID != turnID {
		t.Fatalf("重放事件必须带回合身份：got %q want %q", step.events[0].MindFSID, turnID)
	}
}

// replayStepForTest 跳过 ReplayPending 的即时投递，直接取「挂载时第一步会拿到什么」。
// ReplayPending 会把这一步发出去并推进 cursor，事后再 collect 永远是空的。
func replayStepForTest(hub *StreamHub, clientID, sessionKey string) replayStep {
	hub.mu.Lock()
	hub.replayStates[pendingClientKey(clientID, sessionKey)] = &ClientReplayState{
		Status: ClientStreamStatusReplay,
	}
	hub.mu.Unlock()
	return hub.collectReplayStep(clientID, sessionKey)
}
