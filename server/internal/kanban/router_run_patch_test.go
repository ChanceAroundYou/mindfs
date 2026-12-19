package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func patchRunToolEnv(t *testing.T, store *TaskStore, taskID string) *routerToolEnv {
	t.Helper()
	return &routerToolEnv{store: store, brief: briefFor(t, store, taskID), collector: newRouterTurnCollector(RouterConfig{}.Normalized())}
}

func TestRouterPatchRunToolRecordsWholeNodeUpdate(t *testing.T) {
	store, _, run, _ := newWorkflowCommentFixture(t, "task-patch-tool", "run-patch-tool", twoAgentGraph())
	env := patchRunToolEnv(t, store, run.TaskID)
	tool := toolByName(t, env, "router_edit_runflow")
	raw := json.RawMessage(`{"reason":"改验证提示","operations":[{"op":"update_fields","node_id":"verify","fields":{"prompt":"新的验证提示","model":"default"}}]}`)
	if _, err := tool.Handler(context.Background(), raw); err != nil {
		t.Fatalf("handler: %v", err)
	}
	actions := calledActions(t, env)
	if len(actions) != 1 || actions[0].Kind != RouterActionPatchRun {
		t.Fatalf("actions = %+v", actions)
	}
	action := actions[0]
	if action.RunID != run.ID {
		t.Fatalf("run_id=%q want %q", action.RunID, run.ID)
	}
	if action.Patch == nil || len(action.Patch.Operations) != 1 {
		t.Fatalf("patch = %+v", action.Patch)
	}
	if action.Patch.BaseRevision != "1" {
		t.Fatalf("base_revision=%q want 1", action.Patch.BaseRevision)
	}
	op := action.Patch.Operations[0]
	if op.Op != "update_future_node" || op.Node == nil || op.Node.ID != "verify" {
		t.Fatalf("op = %+v", op)
	}
	if op.Node.Kind != NodeKindAgent {
		t.Fatalf("kind=%q want agent", op.Node.Kind)
	}
	if got, _ := op.Node.Params["prompt"].(string); got != "新的验证提示" {
		t.Fatalf("prompt=%q", got)
	}
	if got, _ := op.Node.Params["model"].(string); got != "default" {
		t.Fatalf("model=%q want default", got)
	}
}

func TestRouterPatchRunToolRejectsFrozenNode(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-patch-frozen", "run-patch-frozen", twoAgentGraph())
	startWorkflowAgentNode(t, store, run.ID, "execute", "session-frozen")
	env := patchRunToolEnv(t, store, run.TaskID)
	tool := toolByName(t, env, "router_edit_runflow")
	raw := json.RawMessage(`{"operations":[{"op":"update_fields","node_id":"execute","fields":{"prompt":"太晚了"}}]}`)
	_, err := tool.Handler(ctx, raw)
	if err == nil || !strings.Contains(err.Error(), "frozen") {
		t.Fatalf("err=%v want frozen rejection", err)
	}
	if actions := calledActions(t, env); len(actions) != 0 {
		t.Fatalf("rejected patch must not record an action: %+v", actions)
	}
}

func TestRouterPatchRunToolRejectsInvalidModel(t *testing.T) {
	store, _, run, _ := newWorkflowCommentFixture(t, "task-patch-model", "run-patch-model", twoAgentGraph())
	env := patchRunToolEnv(t, store, run.TaskID)
	tool := toolByName(t, env, "router_edit_runflow")
	raw := json.RawMessage(`{"operations":[{"op":"update_fields","node_id":"verify","fields":{"agent":"claude","model":"definitely-not-a-model"}}]}`)
	if _, err := tool.Handler(context.Background(), raw); err == nil {
		t.Fatal("invalid model accepted")
	}
	if actions := calledActions(t, env); len(actions) != 0 {
		t.Fatalf("rejected patch must not record an action: %+v", actions)
	}
}

func TestRouterPatchRunToolRejectsHarnessField(t *testing.T) {
	store, _, run, _ := newWorkflowCommentFixture(t, "task-patch-harness", "run-patch-harness", twoAgentGraph())
	env := patchRunToolEnv(t, store, run.TaskID)
	tool := toolByName(t, env, "router_edit_runflow")
	raw := json.RawMessage(`{"operations":[{"op":"update_fields","node_id":"verify","fields":{"harness":"claude"}}]}`)
	_, err := tool.Handler(context.Background(), raw)
	if err == nil || !strings.Contains(err.Error(), "harness") {
		t.Fatalf("err=%v want a readable harness rejection", err)
	}
	if actions := calledActions(t, env); len(actions) != 0 {
		t.Fatalf("rejected patch must not record an action: %+v", actions)
	}
}

func TestRouterPatchRunToolAllowsRuntimeEventTurn(t *testing.T) {
	store, _, run, _ := newWorkflowCommentFixture(t, "task-patch-event", "run-patch-event", twoAgentGraph())
	env := patchRunToolEnv(t, store, run.TaskID)
	env.brief.Event = &RouterBriefEvent{}
	tool := toolByName(t, env, "router_edit_runflow")
	raw := json.RawMessage(`{"reason":"事件回合改图","operations":[{"op":"update_fields","node_id":"verify","fields":{"prompt":"事件回合"}}]}`)
	if _, err := tool.Handler(context.Background(), raw); err != nil {
		t.Fatalf("runtime-event turn must allow patch_run: %v", err)
	}
	actions := calledActions(t, env)
	if len(actions) != 1 || actions[0].Kind != RouterActionPatchRun {
		t.Fatalf("actions = %+v", actions)
	}
	if actions[0].Patch == nil || actions[0].Patch.BaseRevision != "1" {
		t.Fatalf("patch = %+v", actions[0].Patch)
	}
}

func TestRouterPatchRunLoopInnerScope(t *testing.T) {
	store, _, run, _ := newWorkflowCommentFixture(t, "task-patch-loop-tool", "run-patch-loop-tool", loopPatchBase())
	env := patchRunToolEnv(t, store, run.TaskID)
	tool := toolByName(t, env, "router_edit_runflow")
	raw := json.RawMessage(`{"operations":[{"op":"update_fields","parent_id":"loop1","node_id":"ia","fields":{"prompt":"内部新提示"}}]}`)
	if _, err := tool.Handler(context.Background(), raw); err != nil {
		t.Fatalf("handler: %v", err)
	}
	actions := calledActions(t, env)
	if len(actions) != 1 || actions[0].Patch == nil || len(actions[0].Patch.Operations) != 1 {
		t.Fatalf("actions = %+v", actions)
	}
	op := actions[0].Patch.Operations[0]
	if op.ParentID != "loop1" || op.Node == nil || op.Node.ID != "ia" {
		t.Fatalf("op = %+v", op)
	}
}

func TestRouterValidateActionsAcceptsPatchRunForCurrentRun(t *testing.T) {
	store, _, run, _ := newWorkflowCommentFixture(t, "task-patch-validate", "run-patch-validate", twoAgentGraph())
	brief := briefFor(t, store, run.TaskID)
	if brief.LatestRun == nil {
		t.Fatal("fixture brief has no latest run")
	}
	patch := WorkflowPatch{BaseRevision: "1", Operations: []WorkflowPatchOperation{
		{ID: "u1", Op: "update_future_node", Node: &WorkflowNode{ID: "verify", Kind: NodeKindAgent, Params: map[string]any{"prompt": "新"}}},
	}}
	if err := validateRouterActions(brief, []RouterAction{{Kind: RouterActionPatchRun, RunID: run.ID, Patch: &patch}}, RouterConfig{}.Normalized()); err != nil {
		t.Fatalf("valid patch rejected: %v", err)
	}
	if err := validateRouterActions(brief, []RouterAction{{Kind: RouterActionPatchRun, RunID: "other-run", Patch: &patch}}, RouterConfig{}.Normalized()); err == nil {
		t.Fatal("patch for a different run accepted")
	}
	if err := validateRouterActions(brief, []RouterAction{{Kind: RouterActionPatchRun, RunID: run.ID}}, RouterConfig{}.Normalized()); err == nil {
		t.Fatal("patch_run without a patch accepted")
	}
}

func TestTeamRoleMapsPatchRunToPlanMutation(t *testing.T) {
	capability, ok := TeamCapabilityForRouterAction(RouterActionPatchRun)
	if !ok || capability != TeamCapPlanMutation {
		t.Fatalf("capability=%q ok=%v want %q", capability, ok, TeamCapPlanMutation)
	}
}

func TestPatchRunUsesEventBoundRun(t *testing.T) {
	brief := &SituationBrief{
		Task:      RouterBriefTask{ID: "task-1", Status: StatusRunning},
		Event:     &RouterBriefEvent{Kind: string(RouterEventRunSettled), RunID: "run-old"},
		LatestRun: &RouterBriefRun{ID: "run-new"},
		EventRun:  &RouterBriefRun{ID: "run-old"},
	}
	if got := routerBriefActionRun(brief); got == nil || got.ID != "run-old" {
		t.Fatalf("event action run = %#v, want run-old", got)
	}
	brief.Event = nil
	if got := routerBriefActionRun(brief); got == nil || got.ID != "run-new" {
		t.Fatalf("user-turn action run = %#v, want run-new", got)
	}
}

func TestPatchWorkflowRunForRouterAppliesFutureNodeUpdate(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-patch-apply", "run-patch-apply", twoAgentGraph())
	patch := WorkflowPatch{BaseRevision: "1", Operations: []WorkflowPatchOperation{
		{ID: "u1", Op: "update_future_node", Node: &WorkflowNode{
			ID: "verify", Name: "verify", Kind: NodeKindAgent,
			Params: map[string]any{"prompt": "直接改掉"},
		}},
	}}
	if err := svc.PatchWorkflowRunForRouter(ctx, root.ID, run.TaskID, run.ID, 1, patch, "直接改"); err != nil {
		t.Fatalf("PatchWorkflowRunForRouter: %v", err)
	}
	fresh, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if fresh.Revision != 2 {
		t.Fatalf("revision=%d want 2", fresh.Revision)
	}
	node, ok := fresh.Graph.node("verify")
	if !ok {
		t.Fatal("verify missing")
	}
	if got, _ := node.Params["prompt"].(string); got != "直接改掉" {
		t.Fatalf("prompt=%q", got)
	}
}

func TestPatchWorkflowRunForRouterRejectsFrozenNode(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-patch-frozen-apply", "run-patch-frozen-apply", twoAgentGraph())
	startWorkflowAgentNode(t, store, run.ID, "execute", "session-frozen-apply")
	patch := WorkflowPatch{BaseRevision: "1", Operations: []WorkflowPatchOperation{
		{ID: "u1", Op: "update_future_node", Node: &WorkflowNode{
			ID: "execute", Name: "execute", Kind: NodeKindAgent, Params: map[string]any{"prompt": "改历史"},
		}},
	}}
	err := svc.PatchWorkflowRunForRouter(ctx, root.ID, run.TaskID, run.ID, 1, patch, "改历史")
	if err == nil || !strings.Contains(err.Error(), "frozen") {
		t.Fatalf("err=%v want frozen", err)
	}
	fresh, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if fresh.Revision != 1 {
		t.Fatalf("rejected patch advanced revision to %d", fresh.Revision)
	}
}

func TestPatchWorkflowRunForRouterLoopInnerAdd(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-patch-loop", "run-patch-loop", loopPatchBase())
	patch := WorkflowPatch{BaseRevision: "1", Operations: []WorkflowPatchOperation{
		{ID: "a1", Op: "add_node", ParentID: "loop1", Node: &WorkflowNode{
			ID: "ic", Name: "ic", Kind: NodeKindNotify, Params: map[string]any{"message": "c"},
		}},
		{ID: "e1", Op: "add_edge", ParentID: "loop1", Edge: &WorkflowEdge{From: "ia", To: "ic"}},
	}}
	if err := svc.PatchWorkflowRunForRouter(ctx, root.ID, run.TaskID, run.ID, 1, patch, "加内部节点"); err != nil {
		t.Fatalf("PatchWorkflowRunForRouter: %v", err)
	}
	fresh, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	loop, ok := fresh.Graph.node("loop1")
	if !ok {
		t.Fatal("loop1 missing")
	}
	inner, err := workflowLoopGraph(loop)
	if err != nil {
		t.Fatalf("inner graph: %v", err)
	}
	if _, ok := inner.node("ic"); !ok {
		t.Fatalf("inner node ic missing: %+v", inner.Nodes)
	}
}

func TestPatchWorkflowRunForRouterReplaySatisfiedIsSuccess(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-patch-replay", "run-patch-replay", twoAgentGraph())
	patch := WorkflowPatch{BaseRevision: "1", Operations: []WorkflowPatchOperation{
		{ID: "u1", Op: "update_future_node", Node: &WorkflowNode{
			ID: "verify", Name: "verify", Kind: NodeKindAgent, Params: map[string]any{"prompt": "幂等"},
		}},
	}}
	if err := svc.PatchWorkflowRunForRouter(ctx, root.ID, run.TaskID, run.ID, 1, patch, "第一次"); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	if err := svc.WaitWorkflowRunIdle(ctx, root.ID, run.TaskID); err != nil {
		t.Fatal(err)
	}
	before, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	// 首次补丁也唤醒调度，调度可能独立推进版本。仅比较两次调度稳定后的快照。
	if before.Revision <= run.Revision || !WorkflowPatchSatisfied(before.Graph, patch) {
		t.Fatalf("first patch not persisted: revision=%d", before.Revision)
	}
	if err := svc.PatchWorkflowRunForRouter(ctx, root.ID, run.TaskID, run.ID, 1, patch, "重放"); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if err := svc.WaitWorkflowRunIdle(ctx, root.ID, run.TaskID); err != nil {
		t.Fatal(err)
	}
	fresh, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if fresh.Revision != before.Revision || !WorkflowPatchSatisfied(fresh.Graph, patch) {
		t.Fatalf("replay changed run: revision %d -> %d", before.Revision, fresh.Revision)
	}
}

func TestPatchWorkflowRunForRouterConflictWhenUnsatisfied(t *testing.T) {
	ctx := context.Background()
	_, svc, run, root := newWorkflowCommentFixture(t, "task-patch-conflict", "run-patch-conflict", twoAgentGraph())
	patch := WorkflowPatch{BaseRevision: "999", Operations: []WorkflowPatchOperation{
		{ID: "u1", Op: "update_future_node", Node: &WorkflowNode{
			ID: "verify", Name: "verify", Kind: NodeKindAgent, Params: map[string]any{"prompt": "stale"},
		}},
	}}
	err := svc.PatchWorkflowRunForRouter(ctx, root.ID, run.TaskID, run.ID, 999, patch, "过期")
	if !errors.Is(err, ErrRunConflict) {
		t.Fatalf("err=%v want ErrRunConflict", err)
	}
}

func TestPatchWorkflowRunForRouterWakesDriverForAddedNode(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-patch-wake", "run-patch-wake", twoAgentGraph())
	runner := &scriptedWorkflowNodeRunner{outcomes: []WorkflowNodeResult{
		{Outcome: WorkflowNodeDone}, {Outcome: WorkflowNodeDone}, {Outcome: WorkflowNodeDone},
	}}
	svc.SetWorkflowNodeRunner(runner)
	patch := WorkflowPatch{BaseRevision: "1", Operations: []WorkflowPatchOperation{
		{ID: "a1", Op: "add_node", Node: &WorkflowNode{
			ID: "more", Name: "more", Kind: NodeKindAgent, Params: map[string]any{"prompt": "新增的节点"},
		}},
		{ID: "e1", Op: "add_edge", Edge: &WorkflowEdge{From: "execute", To: "more"}},
	}}
	if err := svc.PatchWorkflowRunForRouter(ctx, root.ID, run.TaskID, run.ID, 1, patch, "加节点"); err != nil {
		t.Fatalf("PatchWorkflowRunForRouter: %v", err)
	}
	if err := svc.WaitWorkflowRunIdle(ctx, root.ID, run.TaskID); err != nil {
		t.Fatalf("wait idle: %v", err)
	}
	ran := false
	for _, exec := range runner.execs {
		if exec.Node.ID == "more" {
			ran = true
		}
	}
	if !ran {
		t.Fatalf("added node more was never scheduled; execs=%+v", runner.execs)
	}
	runs, err := store.ListWorkflowNodeRuns(ctx, run.ID)
	if err != nil {
		t.Fatalf("node runs: %v", err)
	}
	if len(runs) == 0 {
		t.Fatal("no node runs persisted")
	}
}
