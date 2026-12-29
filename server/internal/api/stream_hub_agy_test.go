package api

import (
	"context"
	"testing"
	"time"

	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/api/usecase"
)

func TestAGYChatHandoff(t *testing.T) {
	for _, status := range []string{"agy_sent", "unknown", "rejected", "record_failed"} {
		t.Run(status, func(t *testing.T) {
			hub := NewStreamHub()
			user, turn := hub.SetPendingUserAt("r", "k", "", "antigravity", "m", "", "", "high", "", false, "original", time.Now(), 3)
			hub.allowChatSteer("k", turn, *user)
			newItem := func(id string) QueuedUserMessage {
				q := QueuedUserMessage{ID: id, PendingUserMessage: *user, steer: &chatSteerTarget{root: "r", turn: turn}}
				q.Content = id
				return q
			}
			_, _, q := hub.reserveOrQueueSessionMessageAuto("r", "k", "", newItem("first"), true)
			if q == nil || q.SteerMode != "agy_prompt" {
				t.Fatal("AGY must support ordinary handoff")
			}
			_, _, q2 := hub.reserveOrQueueSessionMessageAuto("r", "k", "", newItem("second"), true)
			if q2 != nil {
				t.Fatal("second sent before first write")
			}
			if !hub.markAGYSubmitted("r", "k", *q) {
				t.Fatal("handoff not recorded")
			}
			q2copy, ok := hub.claimNextAutoSteer("r", "k")
			if !ok || q2copy.ID != "second" {
				t.Fatal("following user message not released")
			}
			hub.RemoveQueuedSessionMessage("k", "first")
			_, items, _ := hub.queueSnapshot("k")
			if len(items) != 2 || items[1].SteerState != "sent" {
				t.Fatal(items)
			}
			hub.finishChatSteer("r", "k", *q, status)
			hub.finishChatSteer("r", "k", q2copy, "agy_sent")
			_, items, _ = hub.queueSnapshot("k")
			if status == "agy_sent" {
				if len(items) != 0 {
					t.Fatal(items)
				}
			} else if len(items) != 1 || items[0].ID != "first" || items[0].SteerState != status {
				t.Fatal(items)
			}
			if hub.HasQueuedSessionMessage("k") != (status == "rejected") {
				t.Fatal("unsafe retry")
			}
			if !hub.pendingSessions["k"].Active {
				t.Fatal("dropped original turn")
			}
		})
	}
}

func TestAGYSteerReceipt(t *testing.T) {
	send := func(context.Context, string) (types.SteerReceipt, error) { return types.SteerReceiptSent, nil }
	if status := deliverChatSteer(t.Context(), send, "hello", "agy_prompt"); status != "agy_sent" {
		t.Fatal(status)
	}
}

func TestAGYRejectionsPreserveSubmissionOrder(t *testing.T) {
	for _, secondSubmitted := range []bool{false, true} {
		for _, reversed := range []bool{false, true} {
			h := NewStreamHub()
			u, turn := h.SetPendingUserAt("r", "k", "", "antigravity", "m", "", "", "high", "", false, "original", time.Now(), 3)
			h.allowChatSteer("k", turn, *u)
			add := func(id string) QueuedUserMessage {
				q := QueuedUserMessage{ID: id, PendingUserMessage: *u, steer: &chatSteerTarget{root: "r", turn: turn}}
				q.Content = id
				_, _, claimed := h.reserveOrQueueSessionMessageAuto("r", "k", "", q, true)
				return *claimed
			}
			first := add("first")
			h.markAGYSubmitted("r", "k", first)
			next := add("next")
			if secondSubmitted {
				h.markAGYSubmitted("r", "k", next)
			}
			if reversed {
				first, next = next, first
			}
			h.finishChatSteer("r", "k", first, "rejected")
			h.finishChatSteer("r", "k", next, "rejected")
			_, rows, _ := h.queueSnapshot("k")
			if len(rows) != 2 || rows[0].ID != "first" || rows[1].ID != "next" {
				t.Fatalf("reversed rejected messages: %+v", rows)
			}
		}
	}
}

func TestAGYLateRefusalAfterExecutionChange(t *testing.T) {
	h := NewStreamHub()
	u, turn := h.SetPendingUserAt("r", "k", "", "antigravity", "m", "", "", "high", "", false, "original", time.Now(), 3)
	h.allowChatSteer("k", turn, *u)
	q := QueuedUserMessage{ID: "ticket", PendingUserMessage: *u, steer: &chatSteerTarget{root: "r", turn: turn}}
	_, _, claimed := h.reserveOrQueueSessionMessageAuto("r", "k", "", q, true)
	h.markAGYSubmitted("r", "k", *claimed)
	h.ClearSessionPending("k", turn)
	h.SetPendingUserAt("r", "k", "", "antigravity", "m", "", "", "high", "", false, "new", time.Now(), 5)
	if result := h.finishChatSteer("r", "k", *claimed, "rejected"); result != "unknown" || h.HasQueuedSessionMessage("k") {
		t.Fatal("replayed stale input into new turn", result)
	}
}

func TestAGYSteerOriginLimits(t *testing.T) {
	start := usecase.MessageStart{Model: "m", Mode: "normal", Effort: "high"}
	job := sessionMessageJob{webChat: true, User: PendingUserMessage{Agent: "antigravity", Content: "hello", Model: "m", Mode: "normal", Effort: "high"}}
	if !steerEligibleOrigin(job, start) {
		t.Fatal("plain chat not eligible")
	}
	for _, change := range []func(*sessionMessageJob){
		func(j *sessionMessageJob) { j.webChat = false },
		func(j *sessionMessageJob) { j.User.Content = "[file: .mindfs/upload/image.png]" },
		func(j *sessionMessageJob) { j.User.Model = "new" },
		func(j *sessionMessageJob) { j.User.Mode = "other" },
		func(j *sessionMessageJob) { j.User.Effort = "low" },
		func(j *sessionMessageJob) { j.ClientCtx.Selection = &usecase.Selection{} },
	} {
		next := job
		change(&next)
		if steerEligibleOrigin(next, start) {
			t.Fatal("unsafe origin", next.User)
		}
	}
}
