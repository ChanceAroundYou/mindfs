package api

import (
	"context"
	"testing"
	"time"

	"mindfs/server/internal/agent/types"
)

func batchFixture(t *testing.T) (*StreamHub, QueuedUserMessage) {
	t.Helper()
	h := NewStreamHub()
	u, mid := h.SetPendingUserAt("r", "k", "", "claude", "m", "", "", "", "", false, "original", time.Now(), 3)
	h.allowChatSteer("k", mid, *u)
	q := QueuedUserMessage{ID: "q", PendingUserMessage: *u, steer: &chatSteerTarget{root: "r", turn: mid}}
	q.Content = "change direction"
	h.RegisterTurn("r", "k", "q", true)
	items, queued := h.reserveOrQueueSessionMessage("r", "k", "", q)
	if !queued || items[0].SteerMode != "tool_batch" || items[0].SteerToken == "" {
		t.Fatal("missing explicit batch capability")
	}
	return h, items[0]
}
func TestChatSteerToolBatchRequiresExplicitMode(t *testing.T) {
	h, item := batchFixture(t)
	if _, ok := h.claimChatSteer("r", "k", "q", item.SteerToken, ""); ok {
		t.Fatal("legacy click accepted")
	}
	q, ok := h.claimChatSteer("r", "k", "q", item.SteerToken, "tool_batch")
	if !ok {
		t.Fatal("denied")
	}
	defer q.steer.cancel()
	h.finishChatSteer("r", "k", q, "sent")
	if s := h.pendingSessions["k"]; s.User.Content != "original" || !s.Active {
		t.Fatal("unconfirmed steer changed history")
	}
	out, ok := h.WaitTurn(context.Background(), "r", "k", "q", time.Millisecond)
	if !ok || out.Status != "sent" || !terminalTurnStatus(out.Status) || out.ReplyText != "" {
		t.Fatal(out)
	}
	h.ClearSessionPending("k", "")
	_, items, _ := h.queueSnapshot("k")
	if len(items) != 1 || items[0].SteerState != "sent" || items[0].SteerToken != "" {
		t.Fatal(items)
	}
	if _, _, ok := h.PopQueuedSessionMessage("k", ""); ok {
		t.Fatal("sent twice")
	}
	h.RemoveQueuedSessionMessage("k", "q")
	_, items, _ = h.queueSnapshot("k")
	if len(items) != 0 {
		t.Fatal(items)
	}
}

func TestChatSteerToolBatchWithdrawal(t *testing.T) {
	for _, end := range []func(*StreamHub){
		func(h *StreamHub) { h.FreezeQueuedSessionMessages("k") },
		func(h *StreamHub) { h.MarkSessionAwaiting("r", "k", "ask", true) },
		func(h *StreamHub) { h.ClearSessionPending("k", "") },
	} {
		h, item := batchFixture(t)
		q, ok := h.claimChatSteer("r", "k", "q", item.SteerToken, "tool_batch")
		if !ok {
			t.Fatal("denied")
		}
		end(h)
		if q.steer.ctx.Err() == nil {
			t.Fatal("did not withdraw")
		}
		h.finishChatSteer("r", "k", q, "rejected")
		_, items, _ := h.queueSnapshot("k")
		if len(items) != 1 || items[0].SteerState != "rejected" || items[0].SteerToken != "" {
			t.Fatal(items)
		}
	}
}

func TestChatSteerToolBatchReceipt(t *testing.T) {
	for _, r := range []types.SteerReceipt{types.SteerReceiptConfirmed, types.SteerReceiptSent, types.SteerReceiptRejected, types.SteerReceiptUnknown} {
		got := deliverChatSteer(context.Background(), func(context.Context, string) (types.SteerReceipt, error) { return r, nil }, "msg", "tool_batch")
		want := map[types.SteerReceipt]string{types.SteerReceiptConfirmed: "unknown", types.SteerReceiptSent: "sent", types.SteerReceiptRejected: "rejected", types.SteerReceiptUnknown: "unknown"}[r]
		if got != want {
			t.Fatalf("%s: got %s", r, got)
		}
	}
}

func TestChatSteerBatchSocketHandoff(t *testing.T) {
	hub, item := batchFixture(t)
	h := &WSHandler{AppContext: &AppContext{streamHub: hub}}
	conn := dialHub(t, hub)
	calls := 0
	item.steer.send = func(ctx context.Context, text string) (types.SteerReceipt, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 2*time.Minute || time.Until(deadline) < time.Minute || text != item.Content {
			t.Fatal("wrong batch deadline or body")
		}
		calls++
		return types.SteerReceiptSent, nil
	}
	req := WSRequest{Payload: map[string]any{"root_id": "r", "session_key": "k", "queue_id": "q", "steer_token": item.SteerToken, "steer_mode": "tool_batch"}}
	h.handleSessionQueueSteer("test-client", req)
	before := readBroadcast(t, conn, "session.queue.updated").Payload
	result := readBroadcast(t, conn, "session.queue.steer_result").Payload
	after := readBroadcast(t, conn, "session.queue.updated").Payload
	for _, frame := range []struct {
		payload map[string]any
		state   string
	}{{before, "sending"}, {after, "sent"}} {
		row := frame.payload["queue"].([]any)[0].(map[string]any)
		if row["steer_mode"] != "tool_batch" || row["steer_state"] != frame.state || row["steer_token"] != nil || row["content"] != item.Content {
			t.Fatal(row)
		}
	}
	if result["status"] != "sent" || result["user_seq"] != nil || result["content"] != nil {
		t.Fatal(result)
	}
	h.handleSessionQueueSteer("test-client", req)
	if readBroadcast(t, conn, "session.queue.steer_result").Payload["status"] != "stale" || calls != 1 {
		t.Fatal("duplicate injection")
	}
}
