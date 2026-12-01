package kanban

import (
	"context"
	"testing"
	"time"
)

func TestProjectRouterRunRebuildsSegmentsTurnsAndDedupesEvents(t *testing.T) {
	now := time.Now().UTC()
	events := []RouterEvent{
		{ID: "e2", TaskID: "task", RunID: "run", Kind: RouterEventTurnSettled, Status: RouterEventDone, TurnID: "turn-child", ParentEventID: "e1", ExecutionSegment: "seg-b", NodeID: "node-b", Agent: "subagent", Harness: "codex", Model: "opus", CreatedAt: now.Add(time.Second)},
		{ID: "e1", TaskID: "task", RunID: "run", Kind: RouterEventTurnSettled, Status: RouterEventDone, TurnID: "turn-parent", ExecutionSegment: "seg-a", NodeID: "node-a", Agent: "leader", Harness: "claude", Model: "sonnet", CreatedAt: now},
		{ID: "e1", TaskID: "task", RunID: "run", Kind: RouterEventTurnSettled, Status: RouterEventDone, TurnID: "turn-parent", ExecutionSegment: "seg-a", NodeID: "node-a", CreatedAt: now},
	}
	got, err := ProjectRouterRun(events)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "running" || len(got.Segments) != 2 || len(got.Turns) != 2 {
		t.Fatalf("projection = %#v, want running with two segments and turns", got)
	}
	if got.Turns[0].ParentEventID != "e1" || got.Segments[1].Harness != "codex" {
		t.Fatalf("projection links/metadata = %#v", got)
	}
}

func TestProjectRouterRunRejectsMixedRuns(t *testing.T) {
	_, err := ProjectRouterRun([]RouterEvent{{ID: "e1", TaskID: "task", RunID: "run-a"}, {ID: "e2", TaskID: "task", RunID: "run-b"}})
	if err == nil {
		t.Fatal("mixed runs accepted")
	}
}

func TestProjectRouterRunFromSessionSettlementCarriesNodeMetadata(t *testing.T) {
	ctx := context.Background()
	f := newRouterEventFixture(t)
	f.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"agent-1": NodeRunSuccess})
	f.addNodeRun(t, NodeRun{ID: "run-1:agent-1::0:1", RunID: "run-1", NodeID: "agent-1",
		Attempt: 1, Status: NodeRunSuccess, SessionKey: "sess-node", Agent: "reviewer",
		Harness: "codex", Model: "gpt-5"})

	inserted, err := f.svc.SettleSessionTurn(ctx, f.root.ID, TurnSettledInput{
		SessionKey: "sess-node", TurnID: "turn-1", Excerpt: "done", ToolCalls: 2,
	})
	if err != nil || !inserted {
		t.Fatalf("SettleSessionTurn = %v/%v", inserted, err)
	}
	events := f.list(t, "task-1")
	if len(events) != 1 || events[0].Kind != RouterEventTurnSettled {
		t.Fatalf("events = %+v, want one turn_settled", events)
	}
	ev := events[0]
	if ev.EventSchema != "router.event/v1" || ev.Category != "lifecycle" || ev.Subtype != string(RouterEventTurnSettled) {
		t.Fatalf("event envelope = %q/%q/%q", ev.EventSchema, ev.Category, ev.Subtype)
	}
	if ev.NodeID != "agent-1" || ev.ExecutionSegment != "agent-1" || ev.Agent != "reviewer" || ev.Harness != "codex" || ev.Model != "gpt-5" {
		t.Fatalf("node envelope = %#v", ev)
	}
	if ev.ArtifactRef != "session:sess-node" {
		t.Fatalf("artifact_ref = %q, want session ref", ev.ArtifactRef)
	}

	projection, err := ProjectRouterRun(events)
	if err != nil {
		t.Fatalf("ProjectRouterRun: %v", err)
	}
	if len(projection.Segments) != 1 || len(projection.Turns) != 1 {
		t.Fatalf("projection = %#v, want one segment and turn", projection)
	}
	segment, turn := projection.Segments[0], projection.Turns[0]
	if segment.ID != "agent-1" || segment.NodeID != "agent-1" || segment.Harness != "codex" || segment.Model != "gpt-5" {
		t.Fatalf("segment = %#v, want node metadata", segment)
	}
	if turn.ExecutionSegment != "agent-1" || turn.Harness != "codex" || turn.Model != "gpt-5" || turn.Agent != "reviewer" {
		t.Fatalf("turn = %#v, want node execution metadata", turn)
	}
}
