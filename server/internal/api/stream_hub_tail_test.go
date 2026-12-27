package api

import (
	"testing"
	"time"
)

func TestContinuationNotificationScopedToSession(t *testing.T) {
	h := NewStreamHub()
	conn := dialHub(t, h)
	h.BindSessionClient("s", "test-client")
	at := time.Now().UTC()
	h.tailNotifier("r", "unrelated")(44, "a", at)
	h.tailNotifier("r", "s")(850, "turn", at)
	got := readBroadcast(t, conn, "session.tail.updated").Payload
	if got["root_id"] != "r" || got["session_key"] != "s" || got["seq"] != float64(850) || got["turn_id"] != "turn" || got["updated_at"] != at.Format(time.RFC3339Nano) {
		t.Fatalf("unexpected tail event: %v", got)
	}
	if len(h.ListReplyingSessions()) != 0 {
		t.Fatal("continuation restarted the completed turn")
	}
}
