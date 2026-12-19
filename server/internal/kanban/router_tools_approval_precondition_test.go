package kanban

import (
	"context"
	"encoding/json"
	"testing"
)

func TestRouterCreateApprovalCarriesPrecondition(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	store := newWorkerRequestTask(t, svc, root.ID, "task-approval-precond")

	brief, err := buildSituationBrief(ctx, store, nil, RouterConfig{}.Normalized(),
		Task{ID: "task-approval-precond", RootID: root.ID, Status: StatusRunning}, RouterTriggerWorkerRequest, "")
	if err != nil {
		t.Fatalf("buildSituationBrief: %v", err)
	}
	env := &routerToolEnv{store: store, brief: brief, collector: newRouterTurnCollector(RouterConfig{})}
	spec := env.createApprovalTool()
	args := json.RawMessage(`{
		"action_kind":"workflow.publish_global",
		"summary":"publish workflow",
		"reason":"revision approved",
		"target":{"task_id":"task-approval-precond"},
		"payload":{"workflow_id":"wf-1"},
		"precondition":{"workflow_id":"wf-1","scope":"global","base_draft_revision":"rev-1"}
	}`)
	if _, err := spec.Handler(ctx, args); err != nil {
		t.Fatalf("create approval tool: %v", err)
	}
	actions := env.collector.snapshot()
	if len(actions) != 1 {
		t.Fatalf("recorded actions = %d, want 1", len(actions))
	}
	action := actions[0]
	if got := action.ApprovalPrecondition["base_draft_revision"]; got != "rev-1" {
		t.Fatalf("action precondition = %#v, want base_draft_revision rev-1", action.ApprovalPrecondition)
	}

	fake := &recordingKanbanApprovalCreator{}
	activitySvc := NewActivityService(store, nil, nil)
	activitySvc.SetApprovalCreator(fake)
	if err := activitySvc.applyRouteCreateApproval(ctx,
		&RouterDecision{ID: "dec-precond", TaskID: "task-approval-precond", RootID: root.ID},
		Task{ID: "task-approval-precond", RootID: root.ID}, action); err != nil {
		t.Fatalf("applyRouteCreateApproval: %v", err)
	}
	if len(fake.requests) != 1 {
		t.Fatalf("approval requests = %d, want 1", len(fake.requests))
	}
	got := fake.requests[0].Precondition
	if got["workflow_id"] != "wf-1" || got["scope"] != "global" || got["base_draft_revision"] != "rev-1" {
		t.Fatalf("request precondition not forwarded: %#v", got)
	}
}
