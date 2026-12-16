package api

import (
	"strings"
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/notify"
)

// Summary 继续只保留末尾 1000 字供通知/预览；TurnExcerpt 必须保留同一段完整文本，
// 否则 Router 结算时会看到带 "..." 和中间省略的回包。
func TestPendingSnapshotKeepsFullTurnExcerpt(t *testing.T) {
	hub := NewStreamHub()
	full := strings.Repeat("前", notify.BodyMaxRunes+500) + "【结尾】"
	split := strings.Index(full, "【结尾】")

	hub.AppendReplyEvent("sess-1", StreamEvent{
		Type: "message_chunk",
		Data: agenttypes.MessageChunk{Content: full[:split]},
	})
	hub.AppendReplyEvent("sess-1", StreamEvent{
		Type: "message_chunk",
		Data: agenttypes.MessageChunk{Content: full[split:]},
	})

	snapshot := hub.PendingSessionSnapshot("sess-1")
	if snapshot.TurnExcerpt != full {
		t.Fatalf("turn excerpt truncated: got %d runes, want %d", len([]rune(snapshot.TurnExcerpt)), len([]rune(full)))
	}
	if !strings.HasPrefix(snapshot.Summary, "...") {
		t.Fatalf("summary 仍应保留末尾 1000 字语义，got %q", snapshot.Summary[:min(len(snapshot.Summary), 10)])
	}
}

func TestPendingSnapshotResetsTurnExcerptAfterAuxiliaryEvent(t *testing.T) {
	hub := NewStreamHub()
	hub.AppendReplyEvent("sess-1", StreamEvent{
		Type: string(agenttypes.EventTypeMessageChunk),
		Data: agenttypes.MessageChunk{Content: "before aux"},
	})
	hub.AppendReplyEvent("sess-1", StreamEvent{
		Type: string(agenttypes.EventTypePlanUpdate),
		Data: agenttypes.PlanUpdate{Content: "- inspect"},
	})
	hub.AppendReplyEvent("sess-1", StreamEvent{
		Type: string(agenttypes.EventTypeMessageChunk),
		Data: agenttypes.MessageChunk{Content: "after aux"},
	})

	snapshot := hub.PendingSessionSnapshot("sess-1")
	if snapshot.TurnExcerpt != "after aux" {
		t.Fatalf("turn excerpt = %q, want aux boundary to discard previous content", snapshot.TurnExcerpt)
	}
}
