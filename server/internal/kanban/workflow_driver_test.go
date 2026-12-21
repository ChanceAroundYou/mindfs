package kanban

import (
	"context"
	"strings"
	"testing"
)

func TestWorkflowAdvanceRunsReadyNodesOnceAndProjectsSuccess(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowAttemptFixture(t, "wf-advance-task", "wf-advance-run")
	// 换成 notify -> agent -> notify 的线性图。
	run.Graph = WorkflowDefinition{
		Defaults: &WorkflowDefaults{Model: "sonnet"},
		Nodes: []WorkflowNode{
			{ID: "start", Kind: NodeKindNotify, Params: map[string]any{"message": "开工"}},
			{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现登录页"}},
			{ID: "done", Kind: NodeKindNotify, Params: map[string]any{"message": "完成"}},
		},
		Edges: []WorkflowEdge{{From: "start", To: "build"}, {From: "build", To: "done"}},
	}
	if err := store.SaveRunflow(ctx, run); err != nil {
		t.Fatalf("SaveRunflow: %v", err)
	}
	runner := &scriptedWorkflowNodeRunner{outcomes: []WorkflowNodeResult{{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "ok"}}}}
	svc.SetWorkflowNodeRunner(runner)

	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}
	if runner.runCalls != 1 {
		t.Fatalf("agent dispatched %d times, want 1", runner.runCalls)
	}
	reloaded, err := store.RunflowForTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("RunflowForTask: %v", err)
	}
	for _, id := range []string{"start", "build", "done"} {
		if reloaded.NodeStates[id] != RunflowNodeSuccess {
			t.Fatalf("node %s state = %q, want success (states=%v)", id, reloaded.NodeStates[id], reloaded.NodeStates)
		}
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	// 一轮跑完停在待审核：success 只由用户显式「完成」写入，执行结果要先给用户看。
	if task.Status != StatusPending {
		t.Fatalf("task status = %q, want waiting_user (finished work awaits review)", task.Status)
	}
	nodes, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListRunflowNodes: %v", err)
	}
	if len(nodes) != 3 {
		t.Fatalf("node runs = %d, want 3 (one per node)", len(nodes))
	}
	// 再推进一次不得重复派发或新增 RunflowNode。
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("second AdvanceRunflow: %v", err)
	}
	if runner.runCalls != 1 {
		t.Fatalf("second advance dispatched agent %d times, want still 1", runner.runCalls)
	}
	nodes, err = store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListRunflowNodes after second advance: %v", err)
	}
	if len(nodes) != 3 {
		t.Fatalf("node runs after second advance = %d, want 3", len(nodes))
	}
}

func TestWorkflowAdvanceConditionSelectsRouteAndSkipsUnselectedJoin(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowAttemptFixture(t, "wf-cond-task", "wf-cond-run")
	run.Graph = WorkflowDefinition{
		Defaults: &WorkflowDefaults{Model: "sonnet"},
		Nodes: []WorkflowNode{
			{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现登录页"}},
			{ID: "c", Kind: NodeKindCondition, Params: map[string]any{"expression": "build.output.files > 0", "routes": []any{"pass", "fail"}}},
			{ID: "hit", Kind: NodeKindNotify, Params: map[string]any{"message": "有文件"}},
			{ID: "miss", Kind: NodeKindNotify, Params: map[string]any{"message": "没文件"}},
			{ID: "join", Kind: NodeKindNotify, Params: map[string]any{"message": "汇合"}},
		},
		Edges: []WorkflowEdge{
			{From: "build", To: "c"},
			{From: "c", To: "hit", Route: "pass"},
			{From: "c", To: "miss", Route: "fail"},
			{From: "hit", To: "join"},
			{From: "miss", To: "join"},
		},
	}
	if err := store.SaveRunflow(ctx, run); err != nil {
		t.Fatalf("SaveRunflow: %v", err)
	}
	runner := &scriptedWorkflowNodeRunner{outcomes: []WorkflowNodeResult{{Outcome: WorkflowNodeDone, Output: map[string]any{"files": float64(2)}}}}
	svc.SetWorkflowNodeRunner(runner)

	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}
	reloaded, err := store.RunflowForTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("RunflowForTask: %v", err)
	}
	if got := reloaded.SelectedRoutes["c"]; got != "pass" {
		t.Fatalf("selected route = %q, want pass", got)
	}
	if reloaded.NodeStates["miss"] != RunflowNodeSkipped {
		t.Fatalf("miss state = %q, want skipped", reloaded.NodeStates["miss"])
	}
	for _, id := range []string{"build", "c", "hit", "join"} {
		if reloaded.NodeStates[id] != RunflowNodeSuccess {
			t.Fatalf("node %s state = %q, want success (states=%v)", id, reloaded.NodeStates[id], reloaded.NodeStates)
		}
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusPending {
		t.Fatalf("task status = %q, want waiting_user (finished work awaits review)", task.Status)
	}
	miss, err := store.RunflowNodeByKey(ctx, run.ID, "miss", "", 0)
	if err != nil {
		t.Fatalf("miss node run: %v", err)
	}
	if miss.Status != RunflowNodeSkipped {
		t.Fatalf("miss node run status = %q, want skipped", miss.Status)
	}
	// 选中的 route 必须落盘：重开同一个 task-node DB 后仍能解释既有前缀。
	root := store.root
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("reopen TaskStore: %v", err)
	}
	defer reopened.Close()
	persisted, err := reopened.RunflowForTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("reopened RunflowForTask: %v", err)
	}
	if persisted.SelectedRoutes["c"] != "pass" || persisted.NodeStates["miss"] != RunflowNodeSkipped {
		t.Fatalf("reopened run routes=%v states=%v, want c=pass / miss=skipped", persisted.SelectedRoutes, persisted.NodeStates)
	}
}

func TestWorkflowAdvanceCapabilityFailurePersistsNodeAndStopsWithoutSession(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowAttemptFixture(t, "wf-advance-cap-fail-task", "wf-advance-cap-fail-run")
	run.Graph.Nodes[0].Params["requires"] = []any{"attachments"}
	if err := store.SaveRunflow(ctx, run); err != nil {
		t.Fatalf("SaveRunflow: %v", err)
	}
	runner := &scriptedWorkflowNodeRunner{}
	svc.SetWorkflowNodeRunner(runner)

	err := svc.AdvanceRunflow(ctx, store, run.TaskID)
	if err == nil || !strings.Contains(err.Error(), "attachments") {
		t.Fatalf("AdvanceRunflow err = %v, want capability failure", err)
	}
	if runner.ensureCalls != 0 || runner.runCalls != 0 {
		t.Fatalf("runner dispatched ensure=%d run=%d, want none", runner.ensureCalls, runner.runCalls)
	}
	nodes, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListRunflowNodes: %v", err)
	}
	if len(nodes) != 1 || nodes[0].Status != RunflowNodeFail || nodes[0].SessionKey != "" {
		t.Fatalf("node runs = %#v, want one failed row with no session", nodes)
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusPending {
		t.Fatalf("task status = %q, want pending", task.Status)
	}
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("second AdvanceRunflow: %v", err)
	}
	if runner.runCalls != 0 {
		t.Fatalf("failed capability node re-dispatched %d times", runner.runCalls)
	}
}

func TestWorkflowAdvanceConditionMissingFieldFailsWithoutUserTodo(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowAttemptFixture(t, "wf-cond-bad-task", "wf-cond-bad-run")
	run.Graph = WorkflowDefinition{
		Defaults: &WorkflowDefaults{Model: "sonnet"},
		Nodes: []WorkflowNode{
			{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现登录页"}},
			{ID: "c", Kind: NodeKindCondition, Params: map[string]any{"expression": "build.output.missing > 0", "routes": []any{"pass", "fail"}}},
			{ID: "hit", Kind: NodeKindNotify, Params: map[string]any{"message": "有"}},
			{ID: "miss", Kind: NodeKindNotify, Params: map[string]any{"message": "无"}},
		},
		Edges: []WorkflowEdge{
			{From: "build", To: "c"},
			{From: "c", To: "hit", Route: "pass"},
			{From: "c", To: "miss", Route: "fail"},
		},
	}
	if err := store.SaveRunflow(ctx, run); err != nil {
		t.Fatalf("SaveRunflow: %v", err)
	}
	runner := &scriptedWorkflowNodeRunner{outcomes: []WorkflowNodeResult{{Outcome: WorkflowNodeDone, Output: map[string]any{"files": float64(2)}}}}
	svc.SetWorkflowNodeRunner(runner)

	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}
	cond, err := store.RunflowNodeByKey(ctx, run.ID, "c", "", 0)
	if err != nil {
		t.Fatalf("condition node run: %v", err)
	}
	if cond.Status != RunflowNodeFail {
		t.Fatalf("condition status = %q, want fail (never silently false)", cond.Status)
	}
	if reason, _ := cond.Output["error"].(string); !strings.Contains(reason, "not found") {
		t.Fatalf("condition output = %#v, want missing-field error", cond.Output)
	}
	if _, err := store.RunflowNodeByKey(ctx, run.ID, "hit", "", 0); err == nil {
		t.Fatal("unselected branch must not start after condition error")
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusPending {
		t.Fatalf("task status = %q, want pending", task.Status)
	}
	// Router 从 node_failed 事件里拿诊断原因，不再读诊断活动行。
	events, err := store.ListRunflowEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListRunflowEvents: %v", err)
	}
	var failed *RunflowEvent
	for i := range events {
		if events[i].Type == WorkflowEventNodeFailed {
			failed = &events[i]
		}
	}
	if failed == nil {
		t.Fatalf("events = %#v, want a node_failed event", events)
	}
	if reason, _ := failed.Payload["error"].(string); !strings.Contains(reason, "not found") {
		t.Fatalf("node_failed payload = %#v, want missing-field reason", failed.Payload)
	}
	if failed.NodeID != "c" || failed.RunflowNodeID != "wf-cond-bad-run:c::0" {
		t.Fatalf("node_failed correlation = %#v", failed)
	}
	acts, err := store.ListActivities(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	if len(acts) != 0 {
		t.Fatalf("activities = %#v, want none (condition failures leave no activity shadow)", acts)
	}
}

func TestWorkflowAdvanceNotifyRecordsEventWithoutSessionRunner(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowAttemptFixture(t, "wf-notify-task", "wf-notify-run")
	run.Graph = WorkflowDefinition{Nodes: []WorkflowNode{{ID: "n", Kind: NodeKindNotify, Params: map[string]any{"message": "任务已开始"}}}}
	if err := store.SaveRunflow(ctx, run); err != nil {
		t.Fatalf("SaveRunflow: %v", err)
	}
	runner := &scriptedWorkflowNodeRunner{}
	svc.SetWorkflowNodeRunner(runner)

	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}
	if runner.ensureCalls != 0 || runner.runCalls != 0 {
		t.Fatalf("notify used session runner: ensure=%d run=%d", runner.ensureCalls, runner.runCalls)
	}
	nr, err := store.RunflowNodeByKey(ctx, run.ID, "n", "", 0)
	if err != nil {
		t.Fatalf("notify node run: %v", err)
	}
	if nr.Status != RunflowNodeSuccess {
		t.Fatalf("notify node run status = %q, want success", nr.Status)
	}
	events, err := store.ListRunflowEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListRunflowEvents: %v", err)
	}
	var notified *RunflowEvent
	for i := range events {
		if events[i].Type == WorkflowEventNodeNotified {
			notified = &events[i]
		}
	}
	if notified == nil {
		t.Fatalf("events = %#v, want a node_notified event", events)
	}
	if message, _ := notified.Payload["message"].(string); message != "任务已开始" {
		t.Fatalf("node_notified payload = %#v, want the notify message", notified.Payload)
	}
	if notified.NodeID != "n" || notified.RunflowNodeID != nr.ID {
		t.Fatalf("node_notified correlation = %#v, want run/node ids", notified)
	}
	acts, err := store.ListActivities(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	if len(acts) != 0 {
		t.Fatalf("activities = %#v, want none (notify leaves no activity shadow)", acts)
	}
}
