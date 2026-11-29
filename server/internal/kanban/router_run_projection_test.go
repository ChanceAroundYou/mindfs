package kanban

import (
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
