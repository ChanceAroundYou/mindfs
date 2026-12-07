package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func newWorkerRequestTask(t *testing.T, svc *Service, rootID, taskID string) *TaskStore {
	t.Helper()
	store, err := svc.taskStore(rootID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	if _, err := store.CreateTask(context.Background(),
		Task{ID: taskID, RootID: rootID, Status: StatusPending},
		TaskEvent{ID: taskID + "-event", TaskID: taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return store
}

func TestWorkerRequestEventSupportsDirectTaskWithoutRunID(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	store := newWorkerRequestTask(t, svc, root.ID, "task-wreq")

	payload := WorkerRequestPayload{
		WorkerSessionKey: "sess-worker",
		RequestedAction:  "skip_node",
		Target:           map[string]any{"node_id": "verify"},
		Params:           map[string]any{"attempt": float64(2)},
		Reason:           "upstream fixture unavailable",
	}
	event, err := svc.AppendWorkerRequestEvent(ctx, root.ID, "task-wreq", "", "act-worker-1", payload)
	if err != nil {
		t.Fatalf("AppendWorkerRequestEvent: %v", err)
	}
	if event.Kind != RouterEventWorkerRequest {
		t.Fatalf("kind = %q, want %q", event.Kind, RouterEventWorkerRequest)
	}
	if event.RunID != "" {
		t.Fatalf("RunID = %q, want empty for a direct task", event.RunID)
	}
	if !strings.HasPrefix(event.InstanceKey, "wreq:") {
		t.Fatalf("instance key = %q, want wreq: prefix", event.InstanceKey)
	}

	activities, err := NewActivityStore(store.db).List(ctx, "task-wreq")
	if err != nil {
		t.Fatalf("list activities: %v", err)
	}
	found := false
	for _, act := range activities {
		if act.Type == ActivityTypeSystemEvent && strings.Contains(act.Body, "skip_node") {
			found = true
		}
	}
	if !found {
		t.Fatalf("visible worker upgrade activity missing: %+v", activities)
	}

	if _, err := svc.AppendWorkerRequestEvent(ctx, root.ID, "task-wreq", "", "",
		WorkerRequestPayload{RequestedAction: "skip_node", Reason: strings.Repeat("x", RouterEventMaxPayloadBytes)}); err == nil {
		t.Fatal("oversized payload must be rejected")
	}

	brief, err := BuildEventSituationBrief(ctx, store, event, RouterConfig{Mode: RouterModeCoordinate}.Normalized())
	if err != nil {
		t.Fatalf("BuildEventSituationBrief: %v", err)
	}
	if brief == nil || brief.Event == nil {
		t.Fatalf("brief event missing: %+v", brief)
	}
	if brief.Event.Truncated {
		t.Fatalf("worker_request payload must not be truncated: %+v", brief.Event.Payload)
	}
	if got := brief.Event.Payload["requested_action"]; got != "skip_node" {
		t.Fatalf("requested_action = %v, want skip_node (payload %+v)", got, brief.Event.Payload)
	}
	if brief.Evidence == nil || brief.Evidence.RunStatus != "worker_request" {
		t.Fatalf("evidence run status = %+v, want worker_request", brief.Evidence)
	}
	for _, item := range brief.Evidence.Unverified {
		if strings.Contains(strings.ToLower(item), "run") {
			t.Fatalf("run-less worker_request must not claim a missing run: %+v", brief.Evidence.Unverified)
		}
	}
}

func TestRouterCreateApprovalToolAppliesAndCallsPort(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	store := newWorkerRequestTask(t, svc, root.ID, "task-approval")

	brief, err := buildSituationBrief(ctx, store, nil, RouterConfig{}.Normalized(), Task{ID: "task-approval", RootID: root.ID, Status: StatusRunning}, RouterTriggerWorkerRequest, "")
	if err != nil {
		t.Fatalf("buildSituationBrief: %v", err)
	}
	env := &routerToolEnv{
		store:     store,
		brief:     brief,
		collector: newRouterTurnCollector(RouterConfig{}),
	}
	spec := env.createApprovalTool()
	if spec.Name != "router_create_approval" {
		t.Fatalf("tool name = %q", spec.Name)
	}
	if _, err := spec.Handler(ctx, json.RawMessage(`{"action_kind":"skip_node","summary":"skip verify","reason":"fixture unavailable","target":{"task_id":"task-other"}}`)); err == nil {
		t.Fatal("cross-task approval target must be rejected")
	}
	if _, err := spec.Handler(ctx, json.RawMessage(`{"action_kind":"skip_node","summary":"skip verify","reason":"fixture unavailable","target":{"task_id":"task-approval"}}`)); err != nil {
		t.Fatalf("record approval action: %v", err)
	}
	fake := &recordingKanbanApprovalCreator{}
	activitySvc := NewActivityService(store, nil, nil)
	activitySvc.SetApprovalCreator(fake)
	action := RouterAction{
		Kind:            RouterActionCreateApproval,
		ApprovalAction:  "skip_node",
		ApprovalTarget:  map[string]any{"task_id": "task-approval"},
		ApprovalPayload: map[string]any{"node_id": "verify"},
		Summary:         "skip verify",
		Reason:          "fixture unavailable",
	}
	if err := activitySvc.applyRouteCreateApproval(ctx, &RouterDecision{ID: "dec-1", TaskID: "task-approval", RootID: root.ID}, Task{ID: "task-approval", RootID: root.ID}, action); err != nil {
		t.Fatalf("applyRouteCreateApproval: %v", err)
	}
	if len(fake.requests) != 1 {
		t.Fatalf("approval requests = %d, want 1", len(fake.requests))
	}
	got := fake.requests[0]
	if got.ActionKind != "skip_node" || got.OriginTaskID != "task-approval" || got.OriginRootID != root.ID || got.DecisionID != "dec-1" {
		t.Fatalf("approval request mismatch: %+v", got)
	}
	if got.Payload["node_id"] != "verify" {
		t.Fatalf("approval payload not forwarded: %+v", got.Payload)
	}
	activities, err := NewActivityStore(store.db).List(ctx, "task-approval")
	if err != nil {
		t.Fatalf("list activities: %v", err)
	}
	visible := false
	for _, act := range activities {
		if act.Type == ActivityTypeSystemEvent && strings.Contains(act.Body, "待审批") && strings.Contains(act.Body, "appr-test-1") {
			visible = true
		}
	}
	if !visible {
		t.Fatalf("approval card activity missing: %+v", activities)
	}

	noStore := NewActivityService(store, nil, nil)
	if err := noStore.applyRouteCreateApproval(ctx, &RouterDecision{ID: "dec-2"}, Task{ID: "task-approval", RootID: root.ID}, action); !errors.Is(err, ErrApprovalStoreNotReady) {
		t.Fatalf("missing creator err = %v, want ErrApprovalStoreNotReady", err)
	}
}

type recordingKanbanApprovalCreator struct {
	requests []TaskApprovalRequest
}

func (r *recordingKanbanApprovalCreator) CreateTaskApproval(_ context.Context, in TaskApprovalRequest) (string, error) {
	r.requests = append(r.requests, in)
	return "appr-test-1", nil
}
