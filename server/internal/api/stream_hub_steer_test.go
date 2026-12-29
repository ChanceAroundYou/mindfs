package api

import (
	"context"
	"testing"
	"time"

	"mindfs/server/internal/agent/types"
)

func steerFixture(t *testing.T) (*StreamHub, QueuedUserMessage) {
	t.Helper()
	h := NewStreamHub()
	u, mid := h.SetPendingUserAt("r", "k", "", "codex", "m", "", "", "", "", false, "original", time.Now(), 3)
	h.allowChatSteer("k", mid, *u)
	q := QueuedUserMessage{ID: "q", PendingUserMessage: *u, steer: &chatSteerTarget{root: "r", turn: mid}}
	q.Content = "addition"
	h.RegisterTurn("r", "k", "q", true)
	items, queued := h.reserveOrQueueSessionMessage("r", "k", "", q)
	if !queued || items[0].SteerToken == "" {
		t.Fatal("no ticket")
	}
	return h, items[0]
}

func TestChatSteerClaimLifecycle(t *testing.T) {
	for _, status := range []string{"confirmed", "unknown", "record_failed", "rejected"} {
		t.Run(status, func(t *testing.T) {
			h, item := steerFixture(t)
			if _, ok := h.claimChatSteer("wrong", "k", "q", item.SteerToken, ""); ok {
				t.Fatal("root mismatch")
			}
			q, ok := h.claimChatSteer("r", "k", "q", item.SteerToken, "")
			if !ok {
				t.Fatal("claim")
			}
			if _, ok = h.claimChatSteer("r", "k", "q", item.SteerToken, ""); ok {
				t.Fatal("duplicate")
			}
			h.UpdateQueuedSessionMessage("k", "q", "edited")
			h.RemoveQueuedSessionMessage("k", "q")
			if _, ok = h.PromoteQueuedSessionMessage("k", "q"); ok {
				t.Fatal("promoted")
			}
			h.ClearSessionPending("k", q.steer.turn)
			if _, ok = h.reserveOrQueueSessionMessage("r", "k", "", QueuedUserMessage{ID: "next"}); !ok {
				t.Fatal("bypassed")
			}
			if _, _, ok = h.PopQueuedSessionMessage("k", ""); ok {
				t.Fatal("consumed")
			}
			h.finishChatSteer("r", "k", q, status)
			first, _, ok := h.PopQueuedSessionMessage("k", "")
			if status == "rejected" {
				if !ok || first.ID != "q" || first.Content != "addition" {
					t.Fatal(first)
				}
				return
			}
			if !ok || first.ID != "next" {
				t.Fatal(first)
			}
			if out, ok := h.WaitTurn(context.Background(), "r", "k", "q", time.Millisecond); !ok || !terminalTurnStatus(out.Status) || out.ReplyText != "" {
				t.Fatal(out)
			}
			_, queue, _ := h.queueSnapshot("k")
			if status != "confirmed" {
				if len(queue) != 1 || queue[0].SteerState != status {
					t.Fatal(queue)
				}
				h.RemoveQueuedSessionMessage("k", "q")
				_, queue, _ = h.queueSnapshot("k")
			}
			if len(queue) != 0 {
				t.Fatal(queue)
			}
		})
	}
}
func TestChatSteerInvalidation(t *testing.T) {
	for _, invalidate := range []func(*StreamHub){
		func(h *StreamHub) { h.UpdateQueuedSessionMessage("k", "q", "edit") },
		func(h *StreamHub) { h.FreezeQueuedSessionMessages("k") },
		func(h *StreamHub) {
			h.SetPendingUserAt("r", "k", "", "codex", "m", "", "", "", "", false, "again", time.Now(), 3)
		},
		func(h *StreamHub) { h.pendingSessions["k"].AwaitingAnswer = true },
		func(h *StreamHub) { h.pendingSessions["k"].TaskSession = true },
		func(h *StreamHub) { h.pendingSessions["k"].Finishing = true },
	} {
		h, q := steerFixture(t)
		invalidate(h)
		if _, ok := h.claimChatSteer("r", "k", "q", q.SteerToken, ""); ok {
			t.Fatal("accepted stale ticket")
		}
	}
}
func TestChatSteerUncertainReceipt(t *testing.T) {
	for _, r := range []types.SteerReceipt{types.SteerReceiptSent, types.SteerReceiptUnknown, ""} {
		if got := deliverChatSteer(context.Background(), func(context.Context, string) (types.SteerReceipt, error) { return r, nil }, "hello", ""); got != "unknown" {
			t.Fatal(got)
		}
	}
}

func TestChatSteerOnlyOrdinarySameSettings(t *testing.T) {
	for _, change := range []func(*QueuedUserMessage){
		func(q *QueuedUserMessage) { q.Content = "/compact" },
		func(q *QueuedUserMessage) { q.Content = "see [file: a.png]" },
		func(q *QueuedUserMessage) { q.Model = "another" },
		func(q *QueuedUserMessage) { q.Agent = "claude" },
		func(q *QueuedUserMessage) { q.Agent = "antigravity" },
		func(q *QueuedUserMessage) { q.PlanMode = true },
		func(q *QueuedUserMessage) { q.steer.turn = "other" },
	} {
		h, q := steerFixture(t)
		h.RemoveQueuedSessionMessage("k", "q")
		change(&q)
		items, _ := h.reserveOrQueueSessionMessage("r", "k", "", q)
		if items[0].SteerToken != "" || items[0].steer != nil {
			t.Fatal("issued unsafe ticket")
		}
	}
}

func TestChatSteerSimultaneousClicks(t *testing.T) {
	h, q := steerFixture(t)
	results := make(chan bool, 12)
	for range cap(results) {
		go func() { _, ok := h.claimChatSteer("r", "k", "q", q.SteerToken, ""); results <- ok }()
	}
	wins := 0
	for range cap(results) {
		if <-results {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("claimed %d times", wins)
	}
	h.FreezeQueuedSessionMessages("k")
	h.ClearSessionPending("k", "")
	h.finishChatSteer("r", "k", q, "rejected")
	if _, _, ok := h.PopQueuedSessionMessage("k", ""); ok {
		t.Fatal("manual stop lost")
	}
}

func TestChatSteerDefaultClaimAndFallback(t *testing.T) {
	for _, agent := range []string{"codex", "claude"} {
		t.Run(agent, func(t *testing.T) {
			h := NewStreamHub()
			user, mid := h.SetPendingUserAt("r", "k", "", agent, "m", "", "", "", "", false, "original", time.Now(), 1)
			h.allowChatSteer("k", mid, *user)
			item := QueuedUserMessage{ID: "first", PendingUserMessage: *user, steer: &chatSteerTarget{root: "r", turn: mid}}
			item.Content = "first addition"
			queue, queued, claimed := h.reserveOrQueueSessionMessageAuto("r", "k", "", item, true)
			if !queued || claimed == nil || len(queue) != 1 || queue[0].SteerState != "sending" || queue[0].SteerToken != "" {
				t.Fatalf("not claimed: %#v", queue)
			}
			if agent == "claude" && claimed.SteerMode != batchSteerMode {
				t.Fatalf("wrong mode %q", claimed.SteerMode)
			}
			if claimed.steer.cancel != nil {
				defer claimed.steer.cancel()
			}
			if _, ok := h.claimChatSteer("r", "k", item.ID, "old", claimed.SteerMode); ok {
				t.Fatal("duplicate claimed")
			}
			if _, _, ok := h.PopQueuedSessionMessage("k", ""); ok {
				t.Fatal("claimed item was drained")
			}
		})
	}
	for _, change := range []func(*QueuedUserMessage){
		func(q *QueuedUserMessage) { q.Content = "/compact" },
		func(q *QueuedUserMessage) { q.Content = "[file: x]" },
		func(q *QueuedUserMessage) { q.Model = "different" },
		func(q *QueuedUserMessage) { q.steer = nil },
	} {
		h, item := steerFixture(t)
		h.RemoveQueuedSessionMessage("k", item.ID)
		change(&item)
		queue, queued, claimed := h.reserveOrQueueSessionMessageAuto("r", "k", "", item, true)
		if !queued || claimed != nil || len(queue) != 1 || queue[0].SteerState != "" {
			t.Fatalf("expected normal queue: %#v", queue)
		}
	}
}

func TestChatSteerDefaultSerializesAndRechecksQueuedMessages(t *testing.T) {
	for _, mutate := range []string{"none", "edit", "new-turn", "awaiting"} {
		t.Run(mutate, func(t *testing.T) {
			h, item := steerFixture(t)
			h.RemoveQueuedSessionMessage("k", item.ID)
			_, _, first := h.reserveOrQueueSessionMessageAuto("r", "k", "", item, true)
			if first == nil {
				t.Fatal("first not claimed")
			}
			second := item
			second.ID, second.Content = "second", "second addition"
			second.steer = &chatSteerTarget{root: "r", turn: first.steer.turn}
			h.RegisterTurn("r", "k", second.ID, true)
			queue, queued, claimed := h.reserveOrQueueSessionMessageAuto("r", "k", "", second, true)
			if !queued || claimed != nil || len(queue) != 2 {
				t.Fatal("second bypassed in-flight addition")
			}
			switch mutate {
			case "edit":
				h.UpdateQueuedSessionMessage("k", "second", "changed")
			case "new-turn":
				h.SetPendingUserAt("r", "k", "", "codex", "m", "", "", "", "", false, "new turn", time.Now(), 2)
			case "awaiting":
				h.MarkSessionAwaiting("r", "k", "ask", true)
			}
			h.finishChatSteer("r", "k", *first, "confirmed")
			next, ok := h.claimNextAutoSteer("r", "k")
			if (mutate == "none") != ok {
				t.Fatalf("%s: claim=%v", mutate, ok)
			}
			if ok && (next.ID != "second" || next.Content != "second addition") {
				t.Fatal(next)
			}
		})
	}
}

func TestChatSteerCapturesStreamAnchorAtEachClaim(t *testing.T) {
	h, item := steerFixture(t)
	h.AppendReplyEvent("k", StreamEvent{Type: string(types.EventTypeToolCall), Data: types.ToolCall{CallID: "tool"}})
	h.AppendReplyEvent("k", StreamEvent{Type: string(types.EventTypeThoughtChunk), Data: types.ThoughtChunk{Content: "a"}})
	h.AppendReplyEvent("k", StreamEvent{Type: string(types.EventTypeMessageChunk), Data: types.MessageChunk{Content: "text"}})
	h.AppendReplyEvent("k", StreamEvent{Type: string(types.EventTypeThoughtChunk), Data: types.ThoughtChunk{Content: "😀"}})
	h.AppendReplyEvent("k", StreamEvent{Type: string(types.EventTypeToolCall), Data: types.ToolCall{CallID: "child", Meta: map[string]any{"parentToolUseId": "tool"}}})
	h.AppendReplyEvent("k", StreamEvent{Type: string(types.EventTypeThoughtChunk), Data: types.ThoughtChunk{Content: "ignored", TaskID: "child"}})
	h.AppendReplyEvent("k", StreamEvent{Type: string(types.EventTypeToolCall), Data: types.ToolCall{CallID: "tool"}})
	h.pendingSessions["k"].ReplyingList = nil // replay trimming must not erase the anchor
	q, ok := h.claimChatSteer("r", "k", "q", item.SteerToken, "")
	if !ok {
		t.Fatal("claim")
	}
	if q.steer.anchorTool != "tool" || q.steer.anchorKind != "thought" || q.steer.anchorOffset != 3 || q.steer.anchorTimestamp == "" {
		t.Fatalf("anchor: %+v", q.steer)
	}
	h.AppendReplyEvent("k", StreamEvent{Type: string(types.EventTypeMessageChunk), Data: types.MessageChunk{Content: "later"}})
	if q.steer.anchorKind != "thought" || q.steer.anchorOffset != 3 {
		t.Fatal("anchor moved after claim")
	}
}

func TestChatSteerAnchorAccountsForMessageCorrection(t *testing.T) {
	h, item := steerFixture(t)
	h.AppendReplyEvent("k", StreamEvent{Type: string(types.EventTypeMessageChunk), Data: types.MessageChunk{Content: "old"}})
	h.AppendReplyEvent("k", StreamEvent{Type: string(types.EventTypeMessageCorrection), Data: types.MessageCorrection{Previous: "old", Content: "中😀"}})
	q, ok := h.claimChatSteer("r", "k", "q", item.SteerToken, "")
	if !ok || q.steer.anchorKind != "assistant_text" || q.steer.anchorOffset != 3 {
		t.Fatalf("corrected anchor: %+v", q.steer)
	}
}
