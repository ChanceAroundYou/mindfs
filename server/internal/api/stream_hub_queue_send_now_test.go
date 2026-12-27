package api

import "testing"

func TestQueueSendNowFreezesUntilOutcomeAndPreservesLaterStop(t *testing.T) {
	h := NewStreamHub()
	h.reserveOrQueueSessionMessage("root", "key", "", QueuedUserMessage{ID: "active"})
	h.EnqueueSessionMessage("root", "key", "", QueuedUserMessage{ID: "queued"})
	if _, _, _, _, ok := h.promoteQueuedForSendNow("other", "key", "queued", true); ok {
		t.Fatal("wrong root accepted")
	}
	_, active, target, gen, ok := h.promoteQueuedForSendNow("root", "key", "queued", true)
	if !ok || !active || target != 0 {
		t.Fatalf("promotion: active=%v target=%d ok=%v", active, target, ok)
	}
	if _, _, ok := h.PopQueuedSessionMessage("key", ""); ok {
		t.Fatal("popped during cancellation")
	}
	if _, ok := h.FreezeQueuedSessionMessages("key"); !ok {
		t.Fatal("later stop did not freeze")
	}
	if _, changed := h.finishQueueSendNow("key", gen, true); changed {
		t.Fatal("old request cleared newer freeze")
	}
	_, queue, frozen := h.queueSnapshot("key")
	if !frozen || len(queue) != 1 || queue[0].ID != "queued" {
		t.Fatalf("lost queue: %#v frozen=%v", queue, frozen)
	}
}

func TestQueueSendNowFailureKeepsQueueWithoutBlockingNewMessages(t *testing.T) {
	h := NewStreamHub()
	h.reserveOrQueueSessionMessage("root", "key", "", QueuedUserMessage{ID: "active"})
	h.EnqueueSessionMessage("root", "key", "", QueuedUserMessage{ID: "queued"})
	_, _, _, gen, _ := h.promoteQueuedForSendNow("root", "key", "queued", true)
	h.mu.Lock()
	h.pendingSessions["key"].Active = false
	h.mu.Unlock()
	if _, queued := h.reserveOrQueueSessionMessage("root", "key", "", QueuedUserMessage{ID: "during"}); !queued {
		t.Fatal("started while cancel is in flight")
	}
	h.finishQueueSendNow("key", gen, false)
	_, queue, frozen := h.queueSnapshot("key")
	if !frozen || len(queue) != 2 {
		t.Fatalf("failed cancellation lost queue: %#v frozen=%v", queue, frozen)
	}
	if _, queued := h.reserveOrQueueSessionMessage("root", "key", "", QueuedUserMessage{ID: "after"}); queued {
		t.Fatal("failure blocked a new message")
	}
}
