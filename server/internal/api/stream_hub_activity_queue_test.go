package api

import (
	"testing"

	agt "mindfs/server/internal/agent/types"
)

func TestQueueSendNowRemovedTarget(t *testing.T) {
	h := NewStreamHub()
	h.reserveOrQueueSessionMessage("r", "k", "", QueuedUserMessage{ID: "current"})
	for _, id := range []string{"A", "B"} {
		h.EnqueueSessionMessage("r", "k", "", QueuedUserMessage{ID: id})
	}
	h.FreezeQueuedSessionMessages("k")
	_, active, _, g, ok := h.promoteQueuedForSendNow("r", "k", "B", true)
	if !active || !ok {
		t.Fatal("precondition")
	}
	h.RemoveQueuedSessionMessage("k", "B")
	h.mu.Lock()
	h.pendingSessions["k"].Active = false
	h.mu.Unlock()
	_, changed := h.finishQueueSendNow("k", g, true)
	if item, _, sent := h.PopQueuedSessionMessage("k", ""); sent {
		t.Errorf("cancel succeeded, unfreeze=%t, selected B removed, popped %s", changed, item.ID)
	}
}
func TestParallelToolStillRunning(t *testing.T) {
	s := SessionPendingState{Active: true}
	for _, c := range []agt.ToolCall{{CallID: "A", Status: "running"}, {CallID: "B", Status: "running"}, {CallID: "B", Status: "completed"}} {
		s.observeActivity(StreamEvent{Type: "tool_call_update", Data: c})
	}
	if a := s.currentActivity(); a.Kind != "tool" {
		t.Errorf("A still running=%t but projection=%s", s.activityRunning["A"], a.Kind)
	}
}

func TestQueueSendNowPinsUntilActualPop(t *testing.T) {
	for _, active := range []bool{true, false} {
		h := NewStreamHub()
		if active {
			h.reserveOrQueueSessionMessage("r", "k", "", QueuedUserMessage{ID: "current"})
		}
		h.EnqueueSessionMessage("r", "k", "", QueuedUserMessage{ID: "A"})
		h.EnqueueSessionMessage("r", "k", "", QueuedUserMessage{ID: "B"})
		_, _, _, g, ok := h.promoteQueuedForSendNow("r", "k", "B", true)
		if !ok {
			t.Fatal("promotion")
		}
		if active {
			if _, changed := h.finishQueueSendNow("k", g, true); !changed {
				t.Fatal("cancel succeeded")
			}
			h.ClearSessionPending("k", "")
		}
		h.UpdateQueuedSessionMessage("k", "B", "new content")
		if _, _, sent := h.PopQueuedSessionMessage("k", ""); sent {
			t.Fatalf("edited target sent; active=%v", active)
		}
	}
}

func TestReplayCursorWaitsForSuccessfulWrite(t *testing.T) {
	h := NewStreamHub()
	h.SetPendingUser("r", "s", "", "", "", "", "", "", "", false, "hello")
	h.AppendReplyEvent("s", StreamEvent{Type: "message_chunk", Data: agt.MessageChunk{Content: "first"}})
	key := pendingClientKey("c", "s")
	replay := &ClientReplayState{Status: ClientStreamStatusReplay}
	h.replayStates[key] = replay
	step := h.collectReplayStep("c", "s")
	if len(step.events) != 1 || replay.LastEventSeq != 0 {
		t.Fatal("unsent snapshot advanced replay cursor")
	}
	h.EnqueueSessionMessage("r", "s", "", QueuedUserMessage{ID: "A"})
	if !h.HasReplayClients("r", "s") {
		t.Fatal("queue update ended stream replay")
	}
}

func TestReplayWriteFailureDropsFailedConnection(t *testing.T) {
	h := NewStreamHub()
	dialHub(t, h)
	h.SetPendingUser("r", "s", "", "", "", "", "", "", "", false, "request")
	h.AppendReplyEvent("s", StreamEvent{Type: "message_chunk", Data: agt.MessageChunk{Content: "first"}})
	conn := h.clients["test-client"]
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	h.ReplayPending("r", "test-client", "s")
	if h.clients["test-client"] != nil || h.replayStates[pendingClientKey("test-client", "s")] != nil {
		t.Fatal("failed socket retained")
	}
}

func TestReplayEmptyActiveDoesNotLoseFirstDelta(t *testing.T) {
	h := NewStreamHub()
	h.SetPendingUser("r", "s", "", "", "", "", "", "", "", false, "request")
	state := &ClientReplayState{Status: ClientStreamStatusReplay}
	h.replayStates[pendingClientKey("c", "s")] = state
	if step := h.collectReplayStep("c", "s"); step.live || step.activity == nil {
		t.Fatal("switched before reset write")
	}
	h.AppendReplyEvent("s", StreamEvent{Type: "message_chunk", Data: agt.MessageChunk{Content: "first"}})
	state.snapshotSent = true
	step := h.collectReplayStep("c", "s")
	if len(step.events) != 1 || step.through != 1 {
		t.Fatalf("lost delta %+v", step)
	}
	state.LastEventSeq = step.through
	if step = h.collectReplayStep("c", "s"); !step.live || len(step.events) > 0 {
		t.Fatal("duplicate delta")
	}
}
