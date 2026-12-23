package kanban

import (
	"context"
	"errors"
	"testing"
)

type replayToolReader struct {
	blocks map[string][]RouterToolCallBlock
	errs   map[string]error
}

func (r *replayToolReader) ReadCompletedToolCalls(_ context.Context, _, sessionKey string) ([]RouterToolCallBlock, error) {
	if err := r.errs[sessionKey]; err != nil {
		return nil, err
	}
	return r.blocks[sessionKey], nil
}

func TestReplayCompletedToolStepsIsIdempotentAndPreservesHistoricalTurn(t *testing.T) {
	f := newRouterEventFixture(t)
	ctx := context.Background()
	run := f.addRun(t, "task-1", "run-old", "user", map[string]string{"agent-1": RunflowNodeSuccess})
	if _, err := f.store.SetRunflowSessionKey(ctx, run.ID, "session-old"); err != nil {
		t.Fatal(err)
	}
	f.addRunflowNode(t, RunflowNode{ID: "nr-old", RunID: run.ID, NodeID: "agent-1", Status: RunflowNodeSuccess, SessionKey: "session-old"})
	f.svc.SetRouterToolCallReplayReader(&replayToolReader{blocks: map[string][]RouterToolCallBlock{"session-old": {{TurnID: "turn-old", CallID: "call-old", Title: "edit", Status: "complete", Kind: "edit", Paths: []string{"/repo/a.go"}}}}})
	if err := f.svc.replayCompletedToolSteps(ctx, f.root.ID, f.store); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.replayCompletedToolSteps(ctx, f.root.ID, f.store); err != nil {
		t.Fatal(err)
	}
	events, err := f.events.ListEventsByTask(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("events=%+v", events)
	}
	for _, ev := range events {
		if ev.RunID != run.ID || ev.NodeID != "agent-1" || ev.TurnID != "turn-old" {
			t.Fatalf("event=%+v", ev)
		}
	}
}

func TestReplayCompletedToolStepsSkipsAmbiguousReusedSession(t *testing.T) {
	f := newRouterEventFixture(t)
	ctx := context.Background()
	first := f.addRun(t, "task-1", "run-first", "user", map[string]string{
		"agent-1": RunflowNodeSuccess, "gate-1": RunflowNodeSuccess, "agent-2": RunflowNodeSuccess,
	})
	second := f.addRun(t, "task-1", "run-second", "user", map[string]string{"agent-1": RunflowNodeSuccess})
	f.addRunflowNode(t, RunflowNode{ID: "nr-first", RunID: first.ID, NodeID: "agent-1", Status: RunflowNodeSuccess, SessionKey: "session-shared"})
	f.addRunflowNode(t, RunflowNode{ID: "nr-second", RunID: second.ID, NodeID: "agent-1", Status: RunflowNodeSuccess, SessionKey: "session-shared"})
	f.svc.SetRouterToolCallReplayReader(&replayToolReader{blocks: map[string][]RouterToolCallBlock{
		"session-shared": {{TurnID: "turn-second", CallID: "call-second", Status: "complete", Kind: "read"}},
	}})

	if err := f.svc.replayCompletedToolSteps(ctx, f.root.ID, f.store); err != nil {
		t.Fatal(err)
	}
	events, err := f.events.ListEventsByTask(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatalf("ambiguous session events=%+v", events)
	}
}

func TestReplayCompletedToolStepsContinuesAfterSessionFailure(t *testing.T) {
	f := newRouterEventFixture(t)
	ctx := context.Background()
	run := f.addRun(t, "task-1", "run-1", "user", map[string]string{"agent-1": RunflowNodeSuccess})
	if _, err := f.store.SetRunflowSessionKey(ctx, run.ID, "session-fail"); err != nil {
		t.Fatal(err)
	}
	f.addRunflowNode(t, RunflowNode{ID: "nr-fail", RunID: run.ID, NodeID: "agent-1", Status: RunflowNodeSuccess, SessionKey: "session-fail"})
	f.addRunflowNode(t, RunflowNode{ID: "nr-ok", RunID: run.ID, NodeID: "agent-2", Status: RunflowNodeSuccess, SessionKey: "session-ok"})
	reader := &replayToolReader{blocks: map[string][]RouterToolCallBlock{"session-ok": {{TurnID: "turn-ok", CallID: "call-ok", Status: "complete", Kind: "read"}}}, errs: map[string]error{"session-fail": errors.New("temporarily unavailable")}}
	f.svc.SetRouterToolCallReplayReader(reader)
	if err := f.svc.replayCompletedToolSteps(ctx, f.root.ID, f.store); err == nil {
		t.Fatal("expected retryable replay error")
	}
	events, err := f.events.ListEventsByTask(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].StepID != "tool:call-ok" {
		t.Fatalf("events=%+v", events)
	}
	delete(reader.errs, "session-fail")
	reader.blocks["session-fail"] = []RouterToolCallBlock{{TurnID: "turn-later", CallID: "call-later", Status: "complete", Kind: "read"}}
	if err := f.svc.replayCompletedToolSteps(ctx, f.root.ID, f.store); err != nil {
		t.Fatal(err)
	}
	events, err = f.events.ListEventsByTask(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("retry events=%+v", events)
	}
}

func TestReplayCompletedToolStepsSkipsClosedTranscripts(t *testing.T) {
	for _, tc := range []struct {
		status   string
		archived bool
	}{{StatusSuccess, true}, {StatusSuccess, false}, {StatusCancelled, false}} {
		f := newRouterEventFixture(t)
		ctx := context.Background()
		run := f.addRun(t, "task-1", "run", "user", map[string]string{"agent-1": RunflowNodeSuccess})
		f.addRunflowNode(t, RunflowNode{ID: "node", RunID: run.ID, NodeID: "agent-1", Status: RunflowNodeSuccess, SessionKey: "session"})
		must(t, f.store.UpdateTaskStatus(ctx, "task-1", tc.status, true), "close")
		if tc.archived {
			_, err := f.store.SetTaskArchived(ctx, "task-1", true)
			must(t, err, "archive")
		}
		f.svc.SetRouterToolCallReplayReader(&replayToolReader{errs: map[string]error{"session": errors.New("closed transcript read")}})
		if err := f.svc.replayCompletedToolSteps(ctx, f.root.ID, f.store); err != nil {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestReplayCompletedToolStepsOnlyInsertsMissingEvidence(t *testing.T) {
	f := newRouterEventFixture(t)
	ctx := context.Background()
	run := f.addRun(t, "task-1", "run", "user", map[string]string{"agent-1": RunflowNodeSuccess})
	f.addRunflowNode(t, RunflowNode{ID: "node", RunID: run.ID, NodeID: "agent-1", Status: RunflowNodeSuccess, SessionKey: "session"})
	block := RouterToolCallBlock{TurnID: "first", CallID: "same", Status: "complete", Kind: "edit"}
	reader := &replayToolReader{blocks: map[string][]RouterToolCallBlock{"session": {block}}}
	f.svc.SetRouterToolCallReplayReader(reader)
	must(t, f.svc.replayCompletedToolSteps(ctx, f.root.ID, f.store), "initial replay")
	_, err := f.store.db.Exec(`CREATE TRIGGER reject_duplicate BEFORE INSERT ON router_events
 WHEN EXISTS(SELECT 1 FROM router_events WHERE unique_key=NEW.unique_key)
 BEGIN SELECT RAISE(ABORT,'attempted duplicate insert'); END`)
	must(t, err, "install trigger")
	block.Paths = []string{"a.go"}
	next := block
	next.TurnID = "second"
	reader.blocks["session"] = []RouterToolCallBlock{block, next}
	must(t, f.svc.replayCompletedToolSteps(ctx, f.root.ID, f.store), "incremental replay")
	events, err := f.events.ListEventsByTask(ctx, "task-1")
	must(t, err, "events")
	if len(events) != 4 {
		t.Fatalf("want tool and file in both turns, got %+v", events)
	}
}
