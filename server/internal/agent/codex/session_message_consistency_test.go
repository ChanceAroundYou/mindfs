package codex

import (
	sdk "github.com/fanwenlin/codex-go-sdk/codex"
	"mindfs/server/internal/agent/types"
	"reflect"
	"testing"
)

func TestMessageSnapshotsReconcileByItem(t *testing.T) {
	s := &session{threadID: "thread"}
	var got []types.Event
	s.OnUpdate(func(e types.Event) { got = append(got, e) })
	events := make(chan sdk.ThreadEvent, 14)
	update := func(id, text string) {
		events <- &sdk.ItemUpdatedEvent{Item: &sdk.AgentMessageItem{ID: id, Text: text}}
	}
	complete := func(id, text string) {
		events <- &sdk.ItemCompletedEvent{Item: &sdk.AgentMessageItem{ID: id, Text: text}}
	}
	update("a", "AB")
	update("a", "ABDE")
	complete("a", "ABCDE")
	complete("a", "ABCDE")
	update("a", "AB")
	update("b", "ha")
	update("b", "haha")
	complete("b", "haha")
	complete("c", "haha")
	update("d", "last")
	complete("", "one")
	complete("", "two")
	close(events)
	if _, err := s.handleStreamedEvents(events); err != nil {
		t.Fatal(err)
	}
	if len(got) != 9 {
		t.Fatalf("events: %#v", got)
	}
	chunks := []struct {
		index    int
		id, text string
	}{{0, "a", "AB"}, {1, "a", "DE"}, {3, "b", "ha"}, {4, "b", "ha"}, {5, "c", "haha"}, {6, "d", "last"}}
	for _, w := range chunks {
		c, ok := got[w.index].Data.(types.MessageChunk)
		if !ok || c.ItemID != w.id || c.Content != w.text {
			t.Fatalf("event %d = %#v", w.index, got[w.index])
		}
	}
	correction, ok := got[2].Data.(types.MessageCorrection)
	if !ok || !reflect.DeepEqual(correction, types.MessageCorrection{ItemID: "a", Previous: "ABDE", Content: "ABCDE"}) {
		t.Fatalf("correction = %#v", got[2])
	}
	// Empty native IDs cannot identify replay, but independent completions must survive.
	// They receive distinct internal identities.
}

func TestAnonymousCompletedItemsRemainDistinct(t *testing.T) {
	s := &session{threadID: "t"}
	var chunks []types.MessageChunk
	s.OnUpdate(func(e types.Event) {
		if c, ok := e.Data.(types.MessageChunk); ok {
			chunks = append(chunks, c)
		}
	})
	events := make(chan sdk.ThreadEvent, 2)
	for _, text := range []string{"one", "two"} {
		events <- &sdk.ItemCompletedEvent{Item: &sdk.AgentMessageItem{Text: text}}
	}
	close(events)
	if _, err := s.handleStreamedEvents(events); err != nil {
		t.Fatal(err)
	}
	if len(chunks) != 2 || chunks[0].Content != "one" || chunks[1].Content != "two" || chunks[0].ItemID == chunks[1].ItemID {
		t.Fatalf("chunks=%#v", chunks)
	}
}
