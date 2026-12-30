package usecase

import (
	"context"
	"fmt"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/session"
)

type replayImporter struct {
	rows       []agenttypes.ImportedExchange
	subagents  []agenttypes.ImportedSubagentSession
	onImport   func()
	returnedID string
}

func (*replayImporter) AgentName() string             { return "codex" }
func (*replayImporter) HasTranscriptTimestamps() bool { return false }
func (*replayImporter) ListExternalSessions(context.Context, agenttypes.ListExternalSessionsInput) (agenttypes.ListExternalSessionsResult, error) {
	return agenttypes.ListExternalSessionsResult{}, nil
}
func (i *replayImporter) ImportExternalSession(_ context.Context, in agenttypes.ImportExternalSessionInput) (agenttypes.ImportedExternalSession, error) {
	if i.onImport != nil {
		fn := i.onImport
		i.onImport = nil
		fn()
	}
	id := in.AgentSessionID
	if i.returnedID != "" {
		id = i.returnedID
	}
	return agenttypes.ImportedExternalSession{AgentSessionID: id, Exchanges: i.rows, Subagents: i.subagents, Cursor: agenttypes.ExternalSessionCursor{SourcePath: "untrusted", Offset: 123}}, nil
}

func TestReplayFullDoesNotReimportHistoryOrAdvanceBinding(t *testing.T) {
	ctx := context.Background()
	root, manager := newLiveTailTestManager(t)
	current, _ := seedInterruptedLiveTurn(t, manager)
	before, err := manager.FindAgentBinding(ctx, current.Key, "codex")
	if err != nil {
		t.Fatal(err)
	}
	saved := *before
	rows := make([]agenttypes.ImportedExchange, 0, 192)
	for i := 0; i < 95; i++ {
		rows = append(rows, agenttypes.ImportedExchange{Role: "user", Content: fmt.Sprintf("history %d", i)}, agenttypes.ImportedExchange{Role: "agent", Content: "history answer"})
	}
	rows = append(rows, agenttypes.ImportedExchange{Role: "user", NativeID: current.Exchanges[0].MindFSID}, agenttypes.ImportedExchange{Role: "agent", Aux: []agenttypes.ImportedExchangeAux{{Thought: "thinking"}}, Timestamp: time.Now()}, agenttypes.ImportedExchange{Role: "agent", Content: "final answer", Timestamp: time.Now()})
	svc := &Service{Registry: &syncDeltaTestRegistry{root: *root, manager: manager, importer: &replayImporter{rows: rows}}}
	for i := 0; i < 2; i++ {
		if _, err := svc.SyncExternalSessionDelta(ctx, SyncExternalSessionDeltaInput{RootID: root.ID, Key: current.Key, Full: true}); err != nil {
			t.Fatal(err)
		}
	}
	latest, err := manager.Get(ctx, current.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(latest.Exchanges) != 2 {
		t.Fatalf("got %d exchanges", len(latest.Exchanges))
	}
	blocks := blocksForSeq(t, manager, current.Key, 2)
	if len(blocks) < 2 {
		t.Fatalf("thought and text must share reply seq: %+v", blocks)
	}
	if got := blocksText(blocks); got != "final answer" {
		t.Fatalf("tail %q", got)
	}
	after, err := manager.FindAgentBinding(ctx, current.Key, "codex")
	if err != nil {
		t.Fatal(err)
	}
	if *after != saved {
		t.Fatalf("binding advanced: before %+v after %+v", saved, *after)
	}
}

func TestReplayFallbackRequiresExactUnambiguousUserHistory(t *testing.T) {
	ctx := context.Background()
	_, manager := newLiveTailTestManager(t)
	current, _ := seedOrphanedLiveTurn(t, manager, "first  question")
	// Add a second user so equality checks also establish sequence and uniqueness.
	if _, _, err := persistUserTurnExchange(ctx, manager, current, "last question", "codex", "", "", "", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	current, err := manager.Get(ctx, current.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	base := []agenttypes.ImportedExchange{{Role: "user", Content: "first  question"}, {Role: "agent", Content: "old"}, {Role: "user", Content: "last question"}, {Role: "agent", Content: "answer"}}
	tests := []struct {
		name string
		rows []agenttypes.ImportedExchange
		want bool
	}{
		{"exact", base, true},
		{"internal whitespace", []agenttypes.ImportedExchange{{Role: "user", Content: "first question"}, base[1], base[2], base[3]}, false},
		{"missing user", base[2:], false},
		{"image boundary", append(append([]agenttypes.ImportedExchange{}, base[:2]...), append([]agenttypes.ImportedExchange{{Role: "user"}}, base[2:]...)...), false},
		{"conflicting id", []agenttypes.ImportedExchange{{Role: "user", Content: "first  question", NativeID: "conflict"}, base[1], base[2], base[3]}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := matchReplayTailWithHistory(ctx, manager, current, tt.rows)
			if err != nil {
				t.Fatal(err)
			}
			if (len(got) > 0) != tt.want {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestReplayRejectsBindingChangedDuringImport(t *testing.T) {
	ctx := context.Background()
	root, manager := newLiveTailTestManager(t)
	current, _ := seedInterruptedLiveTurn(t, manager)
	importer := &replayImporter{rows: []agenttypes.ImportedExchange{{Role: "user", NativeID: current.Exchanges[0].MindFSID}, {Role: "agent", Content: "answer"}}}
	importer.onImport = func() {
		if err := manager.UpdateAgentState(ctx, current, "codex", 1, "new-binding"); err != nil {
			t.Fatal(err)
		}
	}
	svc := &Service{Registry: &syncDeltaTestRegistry{root: *root, manager: manager, importer: importer}}
	runLiveTailSync(t, svc, root.ID, current.Key)
	if got := blocksForSeq(t, manager, current.Key, 2); len(got) != 0 {
		t.Fatalf("wrote stale replay: %+v", got)
	}
	runLiveTailSync(t, svc, root.ID, current.Key)
	if got := blocksText(blocksForSeq(t, manager, current.Key, 2)); got != "answer" {
		t.Fatalf("retry not released: %q", got)
	}
}

func TestReplayFullPreservesSubagents(t *testing.T) {
	ctx := context.Background()
	root, manager := newLiveTailTestManager(t)
	current, _ := seedInterruptedLiveTurn(t, manager)
	importer := &replayImporter{subagents: []agenttypes.ImportedSubagentSession{{AgentSessionID: "child", Title: "Child", Exchanges: []agenttypes.ImportedExchange{{Role: "agent", Content: "child answer", Timestamp: time.Now()}}}}}
	svc := &Service{Registry: &syncDeltaTestRegistry{root: *root, manager: manager, importer: importer}}
	for i := 0; i < 2; i++ {
		if _, err := svc.SyncExternalSessionDelta(ctx, SyncExternalSessionDeltaInput{RootID: root.ID, Key: current.Key, Full: true}); err != nil {
			t.Fatal(err)
		}
	}
	children, err := manager.List(ctx, session.ListOptions{ParentSessionKey: current.Key, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(children) != 1 {
		t.Fatalf("children %d", len(children))
	}
	child, err := manager.Get(ctx, children[0].Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(child.Exchanges) != 1 {
		t.Fatalf("child exchanges %d", len(child.Exchanges))
	}
}

func TestReplayRejectsDifferentTranscriptID(t *testing.T) {
	ctx := context.Background()
	root, manager := newLiveTailTestManager(t)
	current, _ := seedInterruptedLiveTurn(t, manager)
	importer := &replayImporter{returnedID: "wrong", rows: []agenttypes.ImportedExchange{{Role: "user", NativeID: current.Exchanges[0].MindFSID}, {Role: "agent", Content: "wrong answer"}}}
	svc := &Service{Registry: &syncDeltaTestRegistry{root: *root, manager: manager, importer: importer}}
	if _, err := svc.SyncExternalSessionDelta(ctx, SyncExternalSessionDeltaInput{RootID: root.ID, Key: current.Key, Full: true}); err != nil {
		t.Fatal(err)
	}
	if got := blocksForSeq(t, manager, current.Key, 2); len(got) != 0 {
		t.Fatalf("accepted wrong session: %+v", got)
	}
}

func TestReplayRejectsRepeatedLastQuestionAndID(t *testing.T) {
	ctx := context.Background()
	_, manager := newLiveTailTestManager(t)
	current, stamp := seedOrphanedLiveTurn(t, manager, "same question")
	if _, _, err := persistUserTurnExchange(ctx, manager, current, "same question", "codex", "", "", "", stamp.Add(time.Minute), nil); err != nil {
		t.Fatal(err)
	}
	current, err := manager.Get(ctx, current.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(current.Exchanges) != 2 {
		t.Fatalf("setup: %d", len(current.Exchanges))
	}
	repeated := []agenttypes.ImportedExchange{{Role: "user", Content: "same question"}, {Role: "user", Content: "same question"}, {Role: "agent", Content: "answer"}}
	got, err := matchReplayTailWithHistory(ctx, manager, current, repeated)
	if err != nil || len(got) != 0 {
		t.Fatalf("repeated text: %v %v", got, err)
	}
	id := current.Exchanges[1].MindFSID
	repeated[0].NativeID = id
	repeated[1].NativeID = id
	got, err = matchReplayTailWithHistory(ctx, manager, current, repeated)
	if err != nil || len(got) != 0 {
		t.Fatalf("repeated id: %v %v", got, err)
	}
}
