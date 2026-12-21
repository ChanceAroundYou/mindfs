package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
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
	if len(activities) != 0 {
		t.Fatalf("worker_request must not write activity rows, got %+v", activities)
	}
	// 升级请求的真值是 router_events 行：幂等由 instanceKey 保证，载荷留在 payload_json。
	listed, err := NewRouterStore(store.db).ListEventsByTask(ctx, "task-wreq")
	if err != nil {
		t.Fatalf("list router events: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("worker_request events = %d, want 1", len(listed))
	}
	if listed[0].Kind != RouterEventWorkerRequest || listed[0].Status != RouterEventPending {
		t.Fatalf("event kind/status = %q/%q, want worker_request/pending", listed[0].Kind, listed[0].Status)
	}
	var eventPayload map[string]any
	if err := json.Unmarshal([]byte(listed[0].PayloadJSON), &eventPayload); err != nil {
		t.Fatalf("event payload: %v", err)
	}
	if eventPayload["requested_action"] != "skip_node" {
		t.Fatalf("requested_action = %v, want skip_node", eventPayload["requested_action"])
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
	if spec.Name != "router_request_approval" {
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
	if len(activities) != 0 {
		t.Fatalf("applyRouteCreateApproval must not write activity rows, got %+v", activities)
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

func TestWorkerRequestEventConsumedByCoordinateRouterAndCreatesApproval(t *testing.T) {
	ctx := context.Background()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)

	approvals := &recordingKanbanApprovalCreator{}
	f.svc.SetApprovalCreator(approvals)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_request_approval",
		args: map[string]any{
			"action_kind": "task.patch_run_graph",
			"summary":     "patch running graph",
			"reason":      "worker needs extra verification node",
			"target":      map[string]any{"task_id": "task-1"},
			"payload":     map[string]any{"add": "verify"},
		},
	}}

	event, err := f.svc.AppendWorkerRequestEvent(ctx, f.root.ID, "task-1", "", "", WorkerRequestPayload{
		WorkerSessionKey: "sess-w1",
		RequestedAction:  "patch_run_graph",
		Target:           map[string]any{"task_id": "task-1"},
		Reason:           "need extra verification node",
	})
	if err != nil {
		t.Fatalf("AppendWorkerRequestEvent: %v", err)
	}
	if strings.TrimSpace(event.TurnID) == "" {
		t.Fatalf("worker_request event must carry deterministic TurnID, got empty: %+v", event)
	}
	// Drain any background wake goroutine and run ConsumeRouterEvents synchronously.
	waitRouterLaneIdle(t, f.router, "task-1", false)
	if stored := f.eventByID(t, "task-1", event.ID); stored.Status == RouterEventPending {
		res, err := f.router.ConsumeRouterEvents(ctx, time.Now().UTC())
		if err != nil {
			t.Fatalf("ConsumeRouterEvents: %v", err)
		}
		if res.Skipped != 0 {
			t.Fatalf("worker_request was skipped: %+v", res)
		}
		waitRouterLaneIdle(t, f.router, "task-1", false)
	}

	stored := f.eventByID(t, "task-1", event.ID)
	if stored.Status != RouterEventDone {
		t.Fatalf("event status = %q (err=%q), want done", stored.Status, stored.LastError)
	}
	if len(approvals.requests) != 1 || approvals.requests[0].ActionKind != "task.patch_run_graph" {
		t.Fatalf("approvals = %+v, want 1 task.patch_run_graph request", approvals.requests)
	}
}

func TestWorkerEscalationFallbackReasonDistinguishesMode(t *testing.T) {
	svc, root := newTestService(t, &fakeRunner{})
	svc.SetRouterConfig(RouterConfig{Mode: RouterModeOff})
	if got := svc.WorkerEscalationFallbackReason(root.ID, "skip_node"); got != "router_not_coordinate" {
		t.Fatalf("mode=off fallback = %q, want router_not_coordinate", got)
	}
	svc.SetRouterConfig(RouterConfig{Mode: RouterModeCoordinate, Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOff}})
	if got := svc.WorkerEscalationFallbackReason(root.ID, "skip_node"); got != "" {
		t.Fatalf("non-supervision action in coordinate mode fallback = %q, want empty", got)
	}
	// 控制权不再要求 supervision 开：off 也把写动作交给 coordinate Router。
	for _, action := range []string{"retry_node", "task.retry_node", "cancel_node", "task.cancel_node"} {
		if got := svc.WorkerEscalationFallbackReason(root.ID, action); got != "" {
			t.Fatalf("action %q with supervision=off fallback = %q, want empty", action, got)
		}
	}
	svc.SetRouterConfig(RouterConfig{Mode: RouterModeCoordinate, Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn}})
	if got := svc.WorkerEscalationFallbackReason(root.ID, "task.retry_node"); got != "" {
		t.Fatalf("action with supervision=on fallback = %q, want empty", got)
	}
}

func TestWorkerRequestEventWithRunIDAttachesNodeEvidence(t *testing.T) {
	ctx := context.Background()
	f := newRouterEventFixture(t)
	run := f.addRun(t, "task-1", "run-1", "worker", map[string]string{"agent-1": string(RunflowNodeRunning)})
	f.addRunflowNode(t, RunflowNode{ID: "nr-verify-1", RunID: run.ID, NodeID: "agent-1", Status: RunflowNodeRunning})

	ev := RouterEvent{
		ID: "revt-run", RootID: f.root.ID, TaskID: "task-1", RunID: run.ID,
		Kind: RouterEventWorkerRequest, InstanceKey: "wreq:run-1",
		PayloadJSON: `{"worker_session_key":"sess-w","requested_action":"skip_node","reason":"blocked"}`,
	}
	brief, err := BuildEventSituationBrief(ctx, f.store, ev, RouterConfig{Mode: RouterModeCoordinate}.Normalized())
	if err != nil {
		t.Fatalf("BuildEventSituationBrief: %v", err)
	}
	if brief.Evidence == nil || len(brief.Evidence.Nodes) == 0 {
		t.Fatalf("worker_request with RunID must attach run node evidence: %+v", brief.Evidence)
	}
}
