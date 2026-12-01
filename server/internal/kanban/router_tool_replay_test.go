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

func TestReplayCompletedToolStepsIsIdempotentAndPreservesHistoricalAttempt(t *testing.T) {
	f := newRouterEventFixture(t)
	ctx := context.Background()
	run := f.addRun(t, "task-1", "run-old", "user", map[string]string{"agent-1": NodeRunSuccess})
	if _, err := f.store.SetWorkflowRunSessionKey(ctx, run.ID, "session-old"); err != nil {
		t.Fatal(err)
	}
	f.addNodeRun(t, NodeRun{ID: "nr-old", RunID: run.ID, NodeID: "agent-1", Attempt: 2, Status: NodeRunSuccess, SessionKey: "session-old"})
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
		if ev.RunID != run.ID || ev.NodeID != "agent-1" || ev.Attempt != 2 || ev.TurnID != "turn-old" {
			t.Fatalf("event=%+v", ev)
		}
	}
}

func TestReplayCompletedToolStepsSkipsAmbiguousReusedSession(t *testing.T) {
	f := newRouterEventFixture(t)
	ctx := context.Background()
	first := f.addRun(t, "task-1", "run-first", "user", map[string]string{
		"agent-1": NodeRunSuccess, "gate-1": NodeRunSuccess, "agent-2": NodeRunSuccess,
	})
	second := f.addRun(t, "task-1", "run-second", "user", map[string]string{"agent-1": NodeRunSuccess})
	f.addNodeRun(t, NodeRun{ID: "nr-first", RunID: first.ID, NodeID: "agent-1", Attempt: 1, Status: NodeRunSuccess, SessionKey: "session-shared"})
	f.addNodeRun(t, NodeRun{ID: "nr-second", RunID: second.ID, NodeID: "agent-1", Attempt: 1, Status: NodeRunSuccess, SessionKey: "session-shared"})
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
	run := f.addRun(t, "task-1", "run-1", "user", map[string]string{"agent-1": NodeRunSuccess})
	if _, err := f.store.SetWorkflowRunSessionKey(ctx, run.ID, "session-fail"); err != nil {
		t.Fatal(err)
	}
	f.addNodeRun(t, NodeRun{ID: "nr-fail", RunID: run.ID, NodeID: "agent-1", Attempt: 1, Status: NodeRunSuccess, SessionKey: "session-fail"})
	f.addNodeRun(t, NodeRun{ID: "nr-ok", RunID: run.ID, NodeID: "agent-2", Attempt: 1, Status: NodeRunSuccess, SessionKey: "session-ok"})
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
