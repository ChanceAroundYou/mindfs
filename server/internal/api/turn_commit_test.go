package api

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestTurnCommitBeforeBroadcast(t *testing.T) {
	app, r, k := newTaskQuestionTestApp(t, "probe-boundary")
	h := app.GetSessionStreamHub()
	m, e := app.GetSessionManager(r)
	if e != nil {
		t.Fatal(e)
	}
	stamp := func() time.Time {
		s, e := m.Get(context.Background(), k, 0)
		if e != nil {
			t.Fatal(e)
		}
		return s.UpdatedAt
	}
	before := stamp()
	a := startTopLevelTurn(app, r, k, "probe", "hello", "A")
	conn := dialHub(t, h)
	h.BindSessionClient(k, "test-client")
	h.mu.Lock()
	h.replayStates[pendingClientKey("slow", k)] = &ClientReplayState{Status: ClientStreamStatusReplay}
	h.mu.Unlock()
	end := make(chan bool)
	go func() { app.EndSessionTurn(r, k, "req", a); close(end) }()
	resp := readBroadcast(t, conn, "session.done")
	if len(h.ListReplyingSessions()) > 0 || !stamp().After(before) {
		t.Error("done published before state commit")
	}
	payload := resp.Payload
	rows, _, _ := h.CompletionsSince(0)
	if len(rows) != 1 || payload["completion_seq"] != float64(rows[0].Seq) {
		t.Errorf("done and ledger must share seq: %v", payload["completion_seq"])
	}
	for _, field := range []string{"epoch", "revision", "execution_id", "updated_at", "turn_id"} {
		if payload[field] == nil {
			t.Error("missing", field)
		}
	}
	select {
	case <-end:
	case <-time.After(time.Second):
		t.Error("blocked by replay")
		<-end
	}
	h.BroadcastSessionStream(r, k, &StreamEvent{Type: "message_chunk", MindFSID: a, Timestamp: time.Now()})
	for _, item := range h.ListReplyingSessions() {
		if item.Status == "replying" {
			t.Error("late stream revived execution")
		}
	}
}
func TestTurnCommitOnceAcrossHandoff(t *testing.T) {
	app, r, k := newTaskQuestionTestApp(t, "probe-handoff")
	h := app.GetSessionStreamHub()
	a := startTopLevelTurn(app, r, k, "probe", "hello", "A")
	h.EnqueueSessionMessage(r, k, "probe", QueuedUserMessage{ID: "B"})
	seq, _ := h.CompletionHead()
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() { app.EndSessionTurn(r, k, "req", a) })
	}
	wg.Wait()
	if _, _, ok := h.PopQueuedSessionMessage(k, ""); !ok {
		t.Fatal("not popped")
	}
	app.EndSessionTurn(r, k, "req", a)
	app.EndSessionTurn(r, k, "err", "")
	if len(h.ListReplyingSessions()) != 1 {
		t.Error("B lost reservation")
	}
	rows, _, _ := h.CompletionsSince(seq)
	if len(rows) != 1 {
		t.Errorf("got %d completions", len(rows))
	}
}

func TestTurnCommitRejectsPriorStream(t *testing.T) {
	h := NewStreamHub()
	h.SetPendingReply("root", "k", "title", "B")
	h.AppendStreamEvent("root", "k", StreamEvent{Type: "message_chunk", MindFSID: "A"})
	s := h.pendingSessions["k"]
	if len(s.ReplyingList) > 0 {
		t.Error("late A in B replay")
	}
}
