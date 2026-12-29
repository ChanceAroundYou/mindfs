package session

import (
	"context"
	"strings"
	"testing"
)

func TestAppendChatSteerPersistsOnOriginalUserExchange(t *testing.T) {
	m := newBlockTestManager(t)
	key := newBlockTestSession(t, m)
	turnID := "11111111-2222-3333-4444-555555555555"
	writeExchangeLog(t, m, key, []Exchange{{Seq: 1, Role: "user", MindFSID: turnID}})
	if err := m.AppendBlocks(context.Background(), key, []Block{{Seq: 1, Pos: 0, Type: BlockTypeText, Text: "original user text", Step: 0, MindFSID: turnID}}); err != nil {
		t.Fatal(err)
	}
	if err := m.AppendChatSteer(key, 1, turnID, "queue-1", "continue from here"); err != nil {
		t.Fatal(err)
	}
	if err := m.AppendChatSteer(key, 1, turnID, "queue-1", "continue from here"); err != nil {
		t.Fatalf("idempotent retry: %v", err)
	}
	if err := m.AppendChatSteer(key, 1, turnID, "queue-1", "different payload"); err == nil {
		t.Fatal("accepted queue ID with different content")
	}
	blocks, err := m.ReadBlocks(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 2 || blocks[1].Seq != 1 || blocks[1].MindFSID != turnID || blocks[1].Type != BlockTypeSteer || blocks[1].Text != "continue from here" || blocks[1].SteerQueueID != "queue-1" || blocks[1].Revision != 1 {
		t.Fatalf("steer blocks = %#v", blocks)
	}
	if err := m.AppendChatSteer(key, 1, "wrong-id", "queue-2", "bad target"); err == nil {
		t.Fatal("accepted wrong mindfs id")
	}
	if err := m.AppendChatSteer(key, 1, turnID, "queue-3", ""); err == nil {
		t.Fatal("accepted empty content")
	}
}

func TestAppendChatSteerReloadsAsOriginalUserTextAndKeepsLaterAssistantWindow(t *testing.T) {
	m := newBlockTestManager(t)
	key := newBlockTestSession(t, m)
	turnID := "11111111-2222-3333-4444-555555555555"
	writeExchangeLog(t, m, key, []Exchange{
		{Seq: 1, Role: "user", MindFSID: turnID},
		{Seq: 2, Role: "agent", MindFSID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"},
	})
	if err := m.AppendBlocks(context.Background(), key, []Block{{Seq: 1, Pos: 0, Type: BlockTypeText, Text: "original user text", Step: 0, MindFSID: turnID}}); err != nil {
		t.Fatal(err)
	}
	largeAssistant := strings.Repeat("assistant text ", 48000)
	if err := m.AppendBlocks(context.Background(), key, []Block{{Seq: 2, Pos: 0, Type: BlockTypeText, Text: largeAssistant, Step: 0, MindFSID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}}); err != nil {
		t.Fatal(err)
	}
	if err := m.AppendChatSteer(key, 1, turnID, "queue-1", "follow-up"); err != nil {
		t.Fatal(err)
	}
	if err := m.AppendBlocks(context.Background(), key, []Block{{Seq: 2, Pos: 1, Type: BlockTypeText, Text: "assistant continuation", Step: 1, MindFSID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}}); err != nil {
		t.Fatal(err)
	}
	window, err := m.GetBlocksWindow(context.Background(), key, map[int]bool{2: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(window) != 2 || window[0].Text != largeAssistant || window[1].Text != "assistant continuation" {
		t.Fatalf("assistant window lost after low-seq append: blocks=%d", len(window))
	}

	// A fresh manager exercises the disk reload path rather than the writer's cache.
	reopened := NewManager(m.root)
	loaded, err := reopened.Get(context.Background(), key, 0)
	if err != nil {
		t.Fatal(err)
	}
	blocks, err := reopened.GetBlocksWindow(context.Background(), key, map[int]bool{1: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Exchanges) != 2 || len(blocks) != 2 || blocks[0].Text != "original user text" || blocks[1].Text != "follow-up" {
		t.Fatalf("reloaded user text missing: exchanges=%d blocks=%#v", len(loaded.Exchanges), blocks)
	}
}

func TestAppendChatSteerPersistsAnchorAndSentStatus(t *testing.T) {
	m := newBlockTestManager(t)
	key := newBlockTestSession(t, m)
	const turn = "11111111-2222-3333-4444-555555555555"
	writeExchangeLog(t, m, key, []Exchange{{Seq: 1, Role: "user", MindFSID: turn}})
	if err := m.AppendBlocks(context.Background(), key, []Block{{Seq: 1, Pos: 0, Type: BlockTypeText, Text: "original", Step: 0, MindFSID: turn}}); err != nil {
		t.Fatal(err)
	}
	if err := m.AppendChatSteerAt(key, 1, turn, "q", "new", "tool-1", "sent", "thought", 3, "2026-12-29T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	reopened := NewManager(m.root)
	blocks, err := reopened.GetBlocksWindow(context.Background(), key, map[int]bool{1: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 2 || blocks[1].Type != BlockTypeSteer || blocks[1].SteerStatus != "sent" || blocks[1].SteerAnchorTool != "tool-1" || blocks[1].SteerAnchorKind != "thought" || blocks[1].SteerAnchorOffset != 3 || blocks[1].SteerTimestamp == "" {
		t.Fatalf("blocks: %+v", blocks)
	}
}
