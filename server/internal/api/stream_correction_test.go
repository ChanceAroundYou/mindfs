package api

import (
	"encoding/json"
	"strings"
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
)

func TestCorrectionSurvivesStreamReplay(t *testing.T) {
	h := NewStreamHub()
	h.SetPendingReply("root", "s", "test", "turn")
	send := func(e agenttypes.Event) {
		t.Helper()
		wire := updateToEvent(e)
		if wire == nil {
			t.Fatalf("lost %s", e.Type)
		}
		h.AppendReplyEvent("s", *wire)
	}
	chunk := func(x string) {
		send(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: x, ItemID: "private"}})
	}
	chunk("进度")
	send(agenttypes.Event{Type: agenttypes.EventTypeToolCall, Data: agenttypes.ToolCall{CallID: "call"}})
	chunk("ABDE")
	send(agenttypes.Event{Type: agenttypes.EventTypeMessageCorrection, Data: agenttypes.MessageCorrection{ItemID: "private", Previous: "ABDE", Content: "ABCDE", TurnContent: "进度ABCDE"}})
	chunk("!")
	snap := h.PendingSessionSnapshot("s")
	if snap.Summary != "ABCDE!" || snap.TurnExcerpt != "ABCDE!" {
		t.Fatalf("stale summary %q, excerpt %q", snap.Summary, snap.TurnExcerpt)
	}
	var got string
	for _, e := range h.pendingSessions["s"].ReplyingList {
		if e.MindFSID != "turn" || e.EventCursor == "" {
			t.Fatal("missing turn/cursor")
		}
		switch e.Type {
		case "message_chunk":
			got += e.Data.(agenttypes.MessageChunk).Content
		case "message_correction":
			data, err := json.Marshal(e.Data)
			if err != nil || strings.Contains(string(data), "private") || strings.Contains(string(data), "ABDE") {
				t.Fatalf("wire leaked internal state: %s", data)
			}
			var v struct {
				TurnContent string `json:"turnContent"`
			}
			if err := json.Unmarshal(data, &v); err != nil {
				t.Fatal(err)
			}
			got = v.TurnContent
		}
	}
	if got != "进度ABCDE!" {
		t.Fatalf("replay %q", got)
	}
}
