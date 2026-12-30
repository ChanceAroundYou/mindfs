package usecase

import (
	"context"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/session"
)

func TestRepairPollutedReplayFull(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mutate   func(*testing.T, *session.Manager, string, []agenttypes.ImportedExchange)
		full     bool
		want     bool
		noID     bool
		noBlocks bool
		liveTail bool
	}{
		{name: "unique id", full: true, want: true},
		{name: "automatic", full: false},
		{name: "non import candidate", full: true, liveTail: true},
		{name: "candidate already contained", full: true, mutate: func(t *testing.T, m *session.Manager, key string, rows []agenttypes.ImportedExchange) {
			rows[2].Content = "answer"
		}},
		{name: "empty candidate row", full: true, noBlocks: true},
		{name: "unique thought without id", full: true, want: true, noID: true},
		{name: "ambiguous thought without id", full: true, noID: true, mutate: func(t *testing.T, m *session.Manager, key string, rows []agenttypes.ImportedExchange) {
			rows[1].Aux = []agenttypes.ImportedExchangeAux{{Line: 1, Thought: "unique thought"}}
			if err := m.AppendBlocks(context.Background(), key, []session.Block{{Seq: 2, Pos: 1, Type: session.BlockTypeReasoning, Text: "unique thought", Step: turnBlockStep}}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "missing body", full: true, mutate: func(t *testing.T, m *session.Manager, key string, rows []agenttypes.ImportedExchange) {
			rows[1].Content = ""
		}},
		{name: "wrong order", full: true, mutate: func(t *testing.T, m *session.Manager, key string, rows []agenttypes.ImportedExchange) {
			rows[1].Content = "different"
		}},
		{name: "duplicate id", full: true, mutate: func(t *testing.T, m *session.Manager, key string, rows []agenttypes.ImportedExchange) {
			rows[1].NativeID = rows[2].NativeID
		}},
		{name: "empty candidate", full: true, mutate: func(t *testing.T, m *session.Manager, key string, rows []agenttypes.ImportedExchange) {
			rows[2].Content = ""
		}},
		{name: "tool", full: true, mutate: func(t *testing.T, m *session.Manager, key string, rows []agenttypes.ImportedExchange) {
			rows[2].Aux = append(rows[2].Aux, agenttypes.ImportedExchangeAux{ToolCall: &agenttypes.ToolCall{Title: "exec"}})
		}},
		{name: "existing text", full: true, mutate: func(t *testing.T, m *session.Manager, key string, rows []agenttypes.ImportedExchange) {
			if err := m.AppendBlocks(context.Background(), key, []session.Block{{Seq: 3, Pos: 1, Type: session.BlockTypeText, Text: "existing", Step: turnBlockStep}}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root, manager := newLiveTailTestManager(t)
			current, stamp := seedInterruptedLiveTurn(t, manager)
			if err := manager.AppendBlocks(ctx, current.Key, session.BuildTurnBlocks(2, turnBlockStep, current.Exchanges[1].MindFSID, "old answer", nil)); err != nil {
				t.Fatal(err)
			}
			agentID := "answer-id"
			if tc.noID {
				agentID = ""
			}
			source := session.ExchangeSourceImport
			if tc.liveTail {
				source = session.ExchangeSourceLive
			}
			live := session.WithExchangeIdentity(session.WithExchangeSource(ctx, source), session.ExchangeIdentity{MindFSID: "polluted", AgentID: agentID})
			if err := manager.AddExchangeForAgentAt(live, current, "agent", "", "codex", "", "", "", stamp.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			if !tc.noBlocks {
				if err := manager.AppendBlocks(ctx, current.Key, session.BuildTurnBlocks(3, turnBlockStep, "polluted", "", []session.ExchangeAux{{Thought: "unique thought"}})); err != nil {
					t.Fatal(err)
				}
			}
			rows := []agenttypes.ImportedExchange{{Role: "user", NativeID: current.Exchanges[0].MindFSID}, {Role: "agent", Content: "old answer"}, {Role: "agent", NativeID: agentID, Content: "recovered answer", Aux: []agenttypes.ImportedExchangeAux{{Thought: "unique thought"}}}}
			if tc.mutate != nil {
				tc.mutate(t, manager, current.Key, rows)
			}
			importer := &replayImporter{rows: rows}
			svc := &Service{Registry: &syncDeltaTestRegistry{root: *root, manager: manager, importer: importer}}
			for i := 0; i < 2; i++ {
				if _, err := svc.SyncExternalSessionDelta(ctx, SyncExternalSessionDeltaInput{RootID: root.ID, Key: current.Key, Full: tc.full}); err != nil {
					t.Fatal(err)
				}
			}
			blocks := blocksForSeq(t, manager, current.Key, 3)
			count := 0
			for _, b := range blocks {
				if b.Type == session.BlockTypeText && b.Text == "recovered answer" {
					count++
				}
			}
			if (count == 1) != tc.want || count > 1 {
				t.Fatalf("recovered %d times; blocks %+v", count, blocks)
			}
		})
	}
}

func TestRepairPollutedReplayMultipleHistoryWithoutID(t *testing.T) {
	ctx := context.Background()
	root, manager := newLiveTailTestManager(t)
	current, stamp := seedOrphanedLiveTurn(t, manager, "first question")
	if err := manager.AddExchangeForAgentAt(session.WithExchangeSource(ctx, session.ExchangeSourceLive), current, "agent", "", "codex", "", "", "", stamp.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	current, err := manager.Get(ctx, current.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := persistUserTurnExchange(ctx, manager, current, "second question", "codex", "", "", "", stamp.Add(2*time.Second), nil); err != nil {
		t.Fatal(err)
	}
	current, err = manager.Get(ctx, current.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.UpdateAgentState(ctx, current, "codex", 1, "thread-1"); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddExchangeForAgentAt(session.WithExchangeSource(ctx, session.ExchangeSourceLive), current, "agent", "", "codex", "", "", "", stamp.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := manager.AppendBlocks(ctx, current.Key, session.BuildTurnBlocks(4, turnBlockStep, "", "first answer", nil)); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddExchangeForAgentAt(session.WithExchangeSource(ctx, session.ExchangeSourceImport), current, "agent", "", "codex", "", "", "", stamp.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := manager.AppendBlocks(ctx, current.Key, session.BuildTurnBlocks(5, turnBlockStep, "", "", []session.ExchangeAux{{Thought: "distinct thought"}})); err != nil {
		t.Fatal(err)
	}
	rows := []agenttypes.ImportedExchange{{Role: "user", Content: "first question"}, {Role: "agent", Content: "first answer"}, {Role: "user", Content: "second question"}, {Role: "agent", Content: "new answer", Aux: []agenttypes.ImportedExchangeAux{{Thought: "distinct thought"}}}}
	svc := &Service{Registry: &syncDeltaTestRegistry{root: *root, manager: manager, importer: &replayImporter{rows: rows}}}
	for i := 0; i < 2; i++ {
		if _, err := svc.SyncExternalSessionDelta(ctx, SyncExternalSessionDeltaInput{RootID: root.ID, Key: current.Key, Full: true}); err != nil {
			t.Fatal(err)
		}
	}
	blocks := blocksForSeq(t, manager, current.Key, 5)
	if got := blocksText(blocks); got != "new answer" {
		t.Fatalf("body %q, blocks %+v", got, blocks)
	}
}
