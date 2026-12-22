package api

import (
	"context"
	"testing"
	"time"
)

func TestUIFailedReservationCanRetry(t *testing.T) {
	app, _, _ := newTaskQuestionTestApp(t, "ui-retry")
	h := &WSHandler{AppContext: app}
	req := WSRequest{ID: "req", Payload: map[string]any{"root_id": "invalid", "content": "hi", "agent": "claude", "type": "chat"}}
	h.handleSessionMessage(context.Background(), nil, "", req)
	if _, ok := h.reserveClientRequest(req.ID); !ok {
		t.Fatal("failed creation leaves fake acceptance")
	}
}

func TestUIIdentityOnUserMessage(t *testing.T) {
	hub := NewStreamHub()
	conn := dialHub(t, hub)
	hub.BindSessionClient("k", "test-client")
	hub.broadcastUserRequest("msg-77", "root", "k", "chat", "chat", "claude", "", "", "", "", "", false, "same", time.Now(), 5, "turn", "", false)
	resp := readBroadcast(t, conn, "session.user_message")
	row := resp.Payload["exchange"].(map[string]any)
	if row["request_id"] != "msg-77" || resp.Payload["revision"] == nil {
		t.Fatal("missing request or execution revision")
	}
}

func TestUIReplayWhileBindingPreservesFirstRequest(t *testing.T) {
	app, _, _ := newTaskQuestionTestApp(t, "busy-retry")
	h := &WSHandler{AppContext: app}
	h.reserveClientRequest("pending")
	h.handleSessionMessage(context.Background(), nil, "", WSRequest{ID: "pending", Payload: map[string]any{"root_id": "r", "content": "hi", "agent": "claude", "type": "chat"}})
	if _, ok := h.reserveClientRequest("pending"); ok {
		t.Fatal("duplicate dropped first reservation")
	}
}
