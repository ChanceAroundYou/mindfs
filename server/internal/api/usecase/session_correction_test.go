package usecase

import (
	"context"
	"fmt"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/session"
	"testing"
)

func TestTurnCorrectionRemapsAux(t *testing.T) {
	s := &turnStreamState{}
	s.appendMessageChunk(agenttypes.MessageChunk{ItemID: "a", Content: "甲错误"})
	s.addAnchoredAux(session.ExchangeAux{Thought: "x"})
	s.appendMessageChunk(agenttypes.MessageChunk{ItemID: "a", Content: "尾"})
	content, _, ok := s.correct(agenttypes.MessageCorrection{ItemID: "a", Previous: "甲错误尾", Content: "甲好尾"})
	if !ok || content != "甲好尾" {
		t.Fatalf("content=%q ok=%v", content, ok)
	}
	_, aux := s.snapshot()
	if aux[0].Offset != len("甲好") {
		t.Fatalf("offset=%d", aux[0].Offset)
	}
}

func TestProvisionalCorrectionRecoveryAndFormalBlocks(t *testing.T) {
	for _, recover := range []bool{false, true} {
		t.Run(fmt.Sprint(recover), func(t *testing.T) {
			_, m := newLiveTailTestManager(t)
			ctx := context.Background()
			s, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex"})
			if err != nil {
				t.Fatal(err)
			}
			const id = "22222222-3333-4444-5555-666666666666"
			w := newProvisionalStreamWriter(m, s.Key, 1, id)
			var text agenttypes.MessageText
			add := func(v string) { text.Append(agenttypes.MessageChunk{ItemID: "x", Content: v}); w.text(v) }
			add("甲错")
			w.toolCall(agenttypes.ToolCall{CallID: "tool", Title: "tool", Status: "running", Kind: agenttypes.ToolKindExecute})
			add("误尾")
			remap, ok := text.Correct(agenttypes.MessageCorrection{ItemID: "x", Previous: "甲错误尾", Content: "甲好尾"})
			if !ok {
				t.Fatal("correction rejected")
			}
			w.correct(text.String(), remap)
			if recover {
				if err = m.SealProvisionalTurnBlocks(ctx, s.Key, 2, id); err != nil {
					t.Fatal(err)
				}
			} else {
				aux := []session.ExchangeAux{{Offset: len("甲好"), OffsetSet: true, ToolCall: &agenttypes.ToolCall{CallID: "tool", Title: "tool", Status: "running", Kind: agenttypes.ToolKindExecute}}}
				if err = persistTurnBlocks(ctx, m, s.Key, 2, id, text.String(), aux); err != nil {
					t.Fatal(err)
				}
			}
			blocks, err := m.GetBlocksWindow(ctx, s.Key, map[int]bool{2: true})
			if err != nil {
				t.Fatal(err)
			}
			if len(blocks) != 3 || blocks[0].Text != "甲好" || blocks[1].ToolCall == nil || blocks[2].Text != "尾" {
				t.Fatalf("blocks: %#v", blocks)
			}
		})
	}
}

func TestProvisionalCorrectionClearsTextOnRecovery(t *testing.T) {
	_, m := newLiveTailTestManager(t)
	ctx := context.Background()
	s, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	const id = "22222222-3333-4444-5555-666666666666"
	w := newProvisionalStreamWriter(m, s.Key, 1, id)
	var text agenttypes.MessageText
	text.Append(agenttypes.MessageChunk{ItemID: "x", Content: "obsolete"})
	w.text("obsolete")
	remap, ok := text.Correct(agenttypes.MessageCorrection{ItemID: "x", Previous: "obsolete", Content: "corrected"})
	if !ok {
		t.Fatal("correction rejected")
	}
	w.correct(text.String(), remap)
	remap, ok = text.Correct(agenttypes.MessageCorrection{ItemID: "x", Previous: "corrected", Content: ""})
	if !ok {
		t.Fatal("second correction rejected")
	}
	w.correct(text.String(), remap)
	blocks, err := m.ReadProvisionalTurnBlocks(ctx, s.Key, 2, id)
	if err != nil || len(blocks) != 1 || blocks[0].Text != "" || blocks[0].Revision != 2 {
		t.Fatalf("provisional: %#v %v", blocks, err)
	}
	if err = m.SealProvisionalTurnBlocks(ctx, s.Key, 2, id); err != nil {
		t.Fatal(err)
	}
	blocks, err = m.GetBlocksWindow(ctx, s.Key, map[int]bool{2: true})
	if err != nil || len(blocks) != 1 || blocks[0].Text != "" || blocks[0].Revision != 3 {
		t.Fatalf("sealed: %#v %v", blocks, err)
	}
}

func TestSubagentCorrectionPersistsAndForwardsTurn(t *testing.T) {
	_, m := newLiveTailTestManager(t)
	ctx := context.Background()
	child, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	runtime := &fakeUsecaseAgentSession{id: "child"}
	var forwarded agenttypes.MessageCorrection
	finish := attachBackgroundSessionUpdates(ctx, subagentSessionInput{Agent: "codex", Manager: m, OnUpdate: func(_ string, e agenttypes.Event) {
		if c, ok := e.Data.(agenttypes.MessageCorrection); ok {
			forwarded = c
		}
	}}, child, runtime)
	runtime.emit(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{ItemID: "a", Content: "AB"}})
	runtime.emit(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{ItemID: "a", Content: "DE"}})
	runtime.emit(agenttypes.Event{Type: agenttypes.EventTypeMessageCorrection, Data: agenttypes.MessageCorrection{ItemID: "a", Previous: "ABDE", Content: "ABCDE"}})
	finish()
	if forwarded.TurnContent != "ABCDE" {
		t.Fatalf("forwarded=%#v", forwarded)
	}
	loaded, err := m.Get(ctx, child.Key, 0)
	if err != nil || len(loaded.Exchanges) != 1 || loaded.Exchanges[0].LegacyContent != "ABCDE" {
		t.Fatalf("loaded=%#v err=%v", loaded, err)
	}
}
