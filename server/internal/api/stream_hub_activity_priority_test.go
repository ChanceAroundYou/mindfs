package api

import (
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

func TestForegroundToolTakesPriorityOverTimerWithoutLosingProtection(t *testing.T) {
	h := NewStreamHub()
	h.SetPendingUser("r", "s", "", "antigravity", "", "", "", "", "", false, "x")
	execution := h.currentExecution("s")
	wake := time.Now().Add(time.Minute).UnixMilli()
	emit := func(id, status string, meta map[string]any) {
		h.AppendStreamEvent("r", "s", StreamEvent{Type: "tool_call_update", Data: agenttypes.ToolCall{CallID: id, Status: status, Meta: meta}})
	}
	emit("timer", "running", map[string]any{"wake_at_ms": wake})
	emit("command", "running", nil)
	if a := h.ListReplyingSessions()[0].Activity; a.Kind != "tool" {
		t.Errorf("foreground activity = %+v", a)
	}
	if !h.scheduledWaitProtected("s", execution, time.Now()) {
		t.Error("timer protection lost during foreground work")
	}
	h.mu.Lock()
	h.replayStates[pendingClientKey("c", "s")] = &ClientReplayState{Status: ClientStreamStatusReplay}
	h.mu.Unlock()
	if a := h.collectReplayStep("c", "s").activity; a == nil || a.Kind != "tool" {
		t.Errorf("replay activity = %+v", a)
	}
	emit("command", "complete", nil)
	if a := h.ListReplyingSessions()[0].Activity; a.Kind != "scheduled_wait" || a.WakeAtMS != wake {
		t.Errorf("remaining timer = %+v", a)
	}
	emit("timer", "complete", nil)
	if h.scheduledWaitProtected("s", execution, time.Now()) {
		t.Error("terminal timer still protected")
	}
}

func TestAGYDispatchIsExecutionScopedAndDoesNotAssertCompletion(t *testing.T) {
	h := NewStreamHub()
	h.SetPendingUser("r", "s", "", "antigravity", "", "", "", "", "", false, "x")
	emit := func(id, status string, meta map[string]any) {
		h.AppendStreamEvent("r", "s", StreamEvent{Type: "tool_call_update", Data: agenttypes.ToolCall{CallID: id, Status: status, Meta: meta}})
	}
	meta := map[string]any{"agy_subagent_dispatch": true}
	emit("a", "running", meta)
	emit("a", "complete", nil)
	a := h.ListReplyingSessions()[0].Activity
	if a.Kind != "subagent_dispatched" || !a.SubagentDispatched {
		t.Fatalf("dispatch = %+v", a)
	}
	h.mu.Lock()
	h.replayStates[pendingClientKey("c", "s")] = &ClientReplayState{Status: ClientStreamStatusReplay}
	h.mu.Unlock()
	if a := h.collectReplayStep("c", "s").activity; a == nil || a.Kind != "subagent_dispatched" || !a.SubagentDispatched {
		t.Fatalf("replay dispatch = %+v", a)
	}
	h.AppendStreamEvent("r", "s", StreamEvent{Type: "message_chunk", Data: agenttypes.MessageChunk{Content: "reply"}})
	a = h.ListReplyingSessions()[0].Activity
	if a.Kind != "generating" || !a.SubagentDispatched {
		t.Fatalf("reply = %+v", a)
	}
	emit("b", "running", meta)
	emit("b", "failed", nil)
	emit("b", "complete", nil)
	if a := h.ListReplyingSessions()[0].Activity; !a.SubagentDispatched {
		t.Fatalf("failed second dispatch hid first: %+v", a)
	}
	h.SetPendingUser("r", "s", "", "antigravity", "", "", "", "", "", false, "next")
	a = h.ListReplyingSessions()[0].Activity
	if a.Kind != "waiting" || a.SubagentDispatched {
		t.Fatalf("new execution = %+v", a)
	}
	emit("c", "running", meta)
	emit("c", "failed", nil)
	emit("c", "complete", nil)
	a = h.ListReplyingSessions()[0].Activity
	if a.Kind != "waiting" || a.SubagentDispatched {
		t.Fatalf("failed dispatch = %+v", a)
	}
}
