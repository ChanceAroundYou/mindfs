package kanban

import (
	"context"
	"strings"
	"testing"
)

func conditionBranchGraph(expr string) WorkflowDefinition {
	return WorkflowDefinition{
		Defaults: &WorkflowDefaults{Model: "sonnet"},
		Nodes: []WorkflowNode{
			{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现登录页"}},
			{ID: "c", Kind: NodeKindCondition, Params: map[string]any{"expression": expr, "routes": []any{"pass", "fail"}}},
			{ID: "hit", Kind: NodeKindNotify, Params: map[string]any{"message": "有"}},
			{ID: "miss", Kind: NodeKindNotify, Params: map[string]any{"message": "无"}},
		},
		Edges: []WorkflowEdge{
			{From: "build", To: "c"},
			{From: "c", To: "hit", Route: "pass"},
			{From: "c", To: "miss", Route: "fail"},
		},
	}
}

func updateNodeExpressionPatch(t *testing.T, graph WorkflowDefinition, nodeID, expr string) WorkflowPatch {
	t.Helper()
	node, ok := workflowNodeByIDTopLevel(graph, nodeID)
	if !ok {
		t.Fatalf("node %q missing from graph", nodeID)
	}
	next := cloneWorkflowNode(node)
	params := make(map[string]any, len(node.Params)+1)
	for k, v := range node.Params {
		params[k] = v
	}
	params["expression"] = expr
	next.Params = params
	return WorkflowPatch{Operations: []WorkflowPatchOperation{{ID: "op-1", Op: "update_future_node", Node: &next}}}
}

func TestRunflowPatchConditionFlipRerunsSkippedBranch(t *testing.T) {
	checkReactivatedBranch(t, false)
}
func TestRunflowPatchConditionFlipReusesSkippedAgent(t *testing.T) { checkReactivatedBranch(t, true) }
func checkReactivatedBranch(t *testing.T, agent bool) {
	t.Helper()
	ctx := context.Background()
	store, svc, run, _ := newWorkflowAttemptFixture(t, "wf-cond-flip-task", "wf-cond-flip-run")
	run.Graph = conditionBranchGraph("build.output.files > 10")
	if agent {
		run.Graph.Nodes[2] = WorkflowNode{ID: "hit", Kind: NodeKindAgent, Params: map[string]any{"prompt": "check result"}}
	}
	if err := store.SaveWorkflowRun(ctx, run); err != nil {
		t.Fatalf("SaveWorkflowRun: %v", err)
	}
	runner := &scriptedWorkflowNodeRunner{outcomes: []WorkflowNodeResult{{Outcome: WorkflowNodeDone, Output: map[string]any{"files": float64(2)}}}}
	svc.SetWorkflowNodeRunner(runner)
	if err := svc.AdvanceWorkflowRun(ctx, store, run.TaskID); err != nil {
		t.Fatalf("first AdvanceWorkflowRun: %v", err)
	}
	before, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID: %v", err)
	}
	if before.NodeStates["hit"] != NodeRunSkipped || before.NodeStates["miss"] != NodeRunSuccess {
		t.Fatalf("initial states = %v, want hit skipped / miss success", before.NodeStates)
	}
	skipped := latestAttemptRow(t, store, run.ID, "hit")
	updated, _, err := store.ApplyWorkflowRunPatch(ctx, run.TaskID, run.ID, before.Revision, updateNodeExpressionPatch(t, before.Graph, "c", "build.output.files > 0"))
	if err != nil {
		t.Fatalf("ApplyWorkflowRunPatch: %v", err)
	}
	if updated.NodeStates["hit"] != NodeRunPending || updated.SelectedRoutes["c"] != "" {
		t.Fatalf("after condition edit states=%v routes=%v, want hit pending and c route cleared", updated.NodeStates, updated.SelectedRoutes)
	}
	if err := svc.AdvanceWorkflowRun(ctx, store, run.TaskID); err != nil {
		t.Fatalf("second AdvanceWorkflowRun: %v", err)
	}
	after, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID(after): %v", err)
	}
	if after.SelectedRoutes["c"] != "pass" || after.NodeStates["hit"] != NodeRunSuccess {
		t.Fatalf("after recompute route=%q hit=%q, want pass/success", after.SelectedRoutes["c"], after.NodeStates["hit"])
	}
	rows, err := store.ListWorkflowNodeRuns(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListWorkflowNodeRuns: %v", err)
	}
	if agent && (runner.runCalls != 2 || runner.execs[1].NodeRun.ID != skipped.ID) {
		t.Errorf("calls=%d expected second execution on %s", runner.runCalls, skipped.ID)
	}
	for _, id := range []string{"c", "hit"} {
		count := 0
		for _, row := range rows {
			if row.NodeID == id {
				count++
				if row.ExecutionGen != 1 || row.Status != NodeRunSuccess {
					t.Errorf("%s: generation=%d status=%s", id, row.ExecutionGen, row.Status)
				}
			}
		}
		if count != 1 {
			t.Errorf("%s: got %d rows, want one", id, count)
		}
	}
}

func TestRunflowPatchConditionRepairsConditionInPlace(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowAttemptFixture(t, "wf-cond-wait-task", "wf-cond-wait-run")
	run.Graph = conditionBranchGraph("build.output.missing > 0")
	if err := store.SaveWorkflowRun(ctx, run); err != nil {
		t.Fatalf("SaveWorkflowRun: %v", err)
	}
	runner := &scriptedWorkflowNodeRunner{outcomes: []WorkflowNodeResult{{Outcome: WorkflowNodeDone, Output: map[string]any{"files": float64(2)}}}}
	svc.SetWorkflowNodeRunner(runner)
	if err := svc.AdvanceWorkflowRun(ctx, store, run.TaskID); err != nil {
		t.Fatalf("first AdvanceWorkflowRun: %v", err)
	}
	first, err := store.WorkflowNodeRunByKey(ctx, run.ID, "c", "", 0, 1)
	if err != nil {
		t.Fatalf("condition attempt 1: %v", err)
	}
	if first.Status != NodeRunWaitingUser {
		t.Fatalf("condition attempt 1 status = %q, want waiting_user", first.Status)
	}
	before, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID: %v", err)
	}
	if _, _, err := store.ApplyWorkflowRunPatch(ctx, run.TaskID, run.ID, before.Revision, updateNodeExpressionPatch(t, before.Graph, "c", "build.output.files > 0")); err != nil {
		t.Fatalf("ApplyWorkflowRunPatch: %v", err)
	}
	if err := svc.AdvanceWorkflowRun(ctx, store, run.TaskID); err != nil {
		t.Fatalf("second AdvanceWorkflowRun: %v", err)
	}
	second, err := store.WorkflowNodeRunByID(ctx, first.ID)
	if err != nil {
		t.Fatalf("recomputed condition: %v", err)
	}
	if second.Status != NodeRunSuccess || second.ExecutionGen != first.ExecutionGen+1 {
		t.Fatalf("recomputed condition status = %q, want success", second.Status)
	}
	after, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID(after): %v", err)
	}
	if after.SelectedRoutes["c"] != "pass" || after.NodeStates["hit"] != NodeRunSuccess {
		t.Fatalf("after repair route=%q hit=%q, want pass/success", after.SelectedRoutes["c"], after.NodeStates["hit"])
	}
}

func TestRunflowPatchRunningNodeAllowsModelOnlyAndRejectsPrompt(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-run-config", "run-run-config", twoAgentGraph())
	startWorkflowAgentNode(t, store, run.ID, "execute", "sess-execute")
	fresh, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID: %v", err)
	}
	execute, _ := workflowNodeByIDTopLevel(fresh.Graph, "execute")
	config := cloneWorkflowNode(execute)
	params := map[string]any{}
	for k, v := range execute.Params {
		params[k] = v
	}
	params["model"] = "sonnet"
	config.Params = params
	patch := WorkflowPatch{Operations: []WorkflowPatchOperation{{ID: "op-1", Op: "update_future_node", Node: &config}}}
	if err := svc.PatchWorkflowRunForRouter(ctx, root.ID, run.TaskID, run.ID, fresh.Revision, patch, "运行中换模型"); err != nil {
		t.Fatalf("PatchWorkflowRunForRouter model-only: %v", err)
	}
	reloaded, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID(after model): %v", err)
	}
	updated, _ := workflowNodeByIDTopLevel(reloaded.Graph, "execute")
	if got, _ := updated.Params["model"].(string); got != "sonnet" {
		t.Fatalf("model = %q, want sonnet", got)
	}
	rows, err := store.ListWorkflowNodeRuns(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListWorkflowNodeRuns: %v", err)
	}
	for _, row := range rows {
		if row.NodeID == "execute" && row.Attempt != 1 {
			t.Fatalf("model-only config opened a new attempt: %+v", row)
		}
	}

	prompt := cloneWorkflowNode(updated)
	params = map[string]any{}
	for k, v := range updated.Params {
		params[k] = v
	}
	params["prompt"] = "改掉运行中节点的提示词"
	prompt.Params = params
	patch = WorkflowPatch{Operations: []WorkflowPatchOperation{{ID: "op-2", Op: "update_future_node", Node: &prompt}}}
	err = svc.PatchWorkflowRunForRouter(ctx, root.ID, run.TaskID, run.ID, reloaded.Revision, patch, "运行中改提示词")
	if err == nil || !strings.Contains(err.Error(), "frozen while running") {
		t.Fatalf("running prompt edit err = %v, want frozen while running", err)
	}
}

func TestEditRunflowSkippedNodeRequeuesInPlace(t *testing.T) {
	ctx := context.Background()
	svc, store, run, _ := newRunflowEditFixture(t)
	skipped := NodeRun{ID: "nr-s1", RunID: run.ID, NodeID: "build", Attempt: 1, Status: NodeRunSkipped}
	if err := store.UpsertWorkflowNodeRun(ctx, skipped); err != nil {
		t.Fatalf("UpsertWorkflowNodeRun: %v", err)
	}
	run.NodeStates["build"] = NodeRunSkipped
	if err := store.SaveWorkflowRun(ctx, run); err != nil {
		t.Fatalf("SaveWorkflowRun: %v", err)
	}
	if _, err := svc.EditRunflowGraph(ctx, "root", run.TaskID, currentRunRevision(t, store, run.ID), runflowEditedGraph(t, WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "重新运行 skipped 节点"}})); err != nil {
		t.Fatalf("EditRunflowGraph skipped: %v", err)
	}
	assertEditedNodeRequeued(t, store, skipped)
}

func TestEditRunflowRollsBackWhenNodeResetFails(t *testing.T) {
	ctx := context.Background()
	svc, store, run, _ := newRunflowEditFixture(t)
	old := NodeRun{ID: "failed", RunID: run.ID, NodeID: "build", Attempt: 1, Status: NodeRunFail, SessionKey: "bound"}
	must(t, store.UpsertWorkflowNodeRun(ctx, old), "seed")
	run.NodeStates["build"] = NodeRunFail
	must(t, store.SaveWorkflowRun(ctx, run), "save")
	before, err := store.WorkflowRunByID(ctx, run.ID)
	must(t, err, "before")
	for _, op := range []string{"INSERT", "UPDATE"} {
		_, err = store.db.ExecContext(ctx, `CREATE TRIGGER fail_reset_`+op+` BEFORE `+op+` ON workflow_node_runs BEGIN SELECT RAISE(ABORT,'injected reset failure');END`)
		must(t, err, "inject")
	}
	_, err = svc.EditRunflowGraph(ctx, "root", run.TaskID, before.Revision, runflowEditedGraph(t, WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "edited"}}))
	if err == nil {
		t.Fatal("injected failure ignored")
	}
	after, err := store.WorkflowRunByID(ctx, run.ID)
	must(t, err, "after")
	if before.Revision != after.Revision || !runflowJSONEqual(before.Graph, after.Graph) || after.NodeStates["build"] != NodeRunFail {
		t.Fatalf("partial graph commit %d -> %d", before.Revision, after.Revision)
	}
}
