package kanban

import (
	"testing"
	"time"
)

func TestProjectSettlementGenerationReceipt(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	state := f.switchToProjectWithEvidence()
	lcCutoverAddRun(t, f.store, "task-1", "run-current", RunflowNodeSuccess)
	f.recordSettlement(t, "run-current")
	check := func(event RouterEvent, want bool) {
		t.Helper()
		got, err := projectSettlementReceived(t.Context(), f.store, state, f.main, event)
		if err != nil || got != want {
			t.Fatalf("event %+v: got %v, err %v, want %v", event, got, err, want)
		}
	}
	legacy := RouterEvent{RunID: "run-current", InstanceKey: "run-current"}
	newer := RouterEvent{RunID: "run-current", InstanceKey: "run-current:gen:new"}
	check(legacy, true)
	check(newer, false)
	failureRequest := "wake-failure"
	_, err := f.store.ProjectCutover().ClaimExecution(t.Context(), ProjectCutoverClaimRequest{RootID: f.root.ID, TaskID: "task-1", Binding: f.binding, Side: ProjectCutoverSideProject, EffectID: failureRequest, ExpectedGeneration: state.Generation})
	must(t, err, "claim failure wake")
	_, _, err = f.svc.PostProjectTaskEvent(t.Context(), f.main, TaskWakeBatch{RootID: f.root.ID, RequestID: failureRequest, TaskWakeTarget: TaskWakeTarget{SessionKey: "sender", UserID: "account"}, Events: []TaskWakeEvent{{TaskID: "task-1", RunID: "run-current", Reason: "run_failed", Attempt: "gen:new"}}})
	must(t, err, "record failure wake")
	check(newer, false)
	request := "wake-new"
	_, err = f.store.ProjectCutover().ClaimExecution(t.Context(), ProjectCutoverClaimRequest{RootID: f.root.ID, TaskID: "task-1", Binding: f.binding, Side: ProjectCutoverSideProject, EffectID: request, ExpectedGeneration: state.Generation})
	must(t, err, "claim new wake")
	_, _, err = f.svc.PostProjectTaskEvent(t.Context(), f.main, TaskWakeBatch{RootID: f.root.ID, RequestID: request, TaskWakeTarget: TaskWakeTarget{SessionKey: "sender", UserID: "account"}, Events: []TaskWakeEvent{{TaskID: "task-1", RunID: "run-current", Reason: "review", Attempt: "gen:new"}}})
	must(t, err, "record new wake")
	check(newer, true)
	check(RouterEvent{RunID: "run-current", InstanceKey: "run-current:gen:delayed"}, false)
}

func TestRouterSettlementGenerationLegacyMigration(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	lcCutoverAddRun(t, f.store, "task-1", "run-current", RunflowNodeSuccess)
	run, err := f.store.RunflowByID(t.Context(), "run-current")
	must(t, err, "run")
	nodes, err := f.store.ListRunflowNodes(t.Context(), run.ID)
	must(t, err, "nodes")
	if len(nodes) == 0 {
		t.Fatal("missing node")
	}
	nodes[0].ExecutionGen = 6
	nodes[0].StartedAt = time.Now().Add(-time.Hour)
	attempt, _ := taskWakeExecutionIdentity(nodes)
	key, err := routerSettlementInstance(t.Context(), f.store, run, nodes)
	must(t, err, "first key")
	if key != run.ID+":"+attempt {
		t.Fatalf("first key %q", key)
	}
	_, _, err = NewRouterStore(f.store.db).InsertEvent(t.Context(), RouterEvent{RootID: f.root.ID, TaskID: run.TaskID, RunID: run.ID, Kind: RouterEventRunSettled, InstanceKey: run.ID, CreatedAt: time.Now().UTC()})
	must(t, err, "legacy event")
	key, err = routerSettlementInstance(t.Context(), f.store, run, nodes)
	must(t, err, "legacy key")
	if key != run.ID {
		t.Fatalf("legacy key %q", key)
	}
	nodes[0].ExecutionGen = 7
	nodes[0].StartedAt = time.Now().Add(time.Minute)
	attempt, _ = taskWakeExecutionIdentity(nodes)
	key, err = routerSettlementInstance(t.Context(), f.store, run, nodes)
	must(t, err, "retry key")
	if key != run.ID+":"+attempt {
		t.Fatalf("retry key %q", key)
	}
}
