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
	if err := store.SaveRunflow(ctx, run); err != nil {
		t.Fatalf("SaveRunflow: %v", err)
	}
	runner := &scriptedWorkflowNodeRunner{outcomes: []WorkflowNodeResult{{Outcome: WorkflowNodeDone, Output: map[string]any{"files": float64(2)}}}}
	svc.SetWorkflowNodeRunner(runner)
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("first AdvanceRunflow: %v", err)
	}
	before, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	if before.NodeStates["hit"] != RunflowNodeSkipped || before.NodeStates["miss"] != RunflowNodeSuccess {
		t.Fatalf("initial states = %v, want hit skipped / miss success", before.NodeStates)
	}
	skipped := latestAttemptRow(t, store, run.ID, "hit")
	updated, _, err := store.ApplyRunflowPatch(ctx, run.TaskID, run.ID, before.Revision, updateNodeExpressionPatch(t, before.Graph, "c", "build.output.files > 0"))
	if err != nil {
		t.Fatalf("ApplyRunflowPatch: %v", err)
	}
	if updated.NodeStates["hit"] != RunflowNodePending || updated.SelectedRoutes["c"] != "" {
		t.Fatalf("after condition edit states=%v routes=%v, want hit pending and c route cleared", updated.NodeStates, updated.SelectedRoutes)
	}
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("second AdvanceRunflow: %v", err)
	}
	after, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID(after): %v", err)
	}
	if after.SelectedRoutes["c"] != "pass" || after.NodeStates["hit"] != RunflowNodeSuccess {
		t.Fatalf("after recompute route=%q hit=%q, want pass/success", after.SelectedRoutes["c"], after.NodeStates["hit"])
	}
	rows, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListRunflowNodes: %v", err)
	}
	if agent && (runner.runCalls != 2 || runner.execs[1].RunflowNode.ID != skipped.ID) {
		t.Errorf("calls=%d expected second execution on %s", runner.runCalls, skipped.ID)
	}
	for _, id := range []string{"c", "hit"} {
		count := 0
		for _, row := range rows {
			if row.NodeID == id {
				count++
				if row.ExecutionGen != 1 || row.Status != RunflowNodeSuccess {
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
	if err := store.SaveRunflow(ctx, run); err != nil {
		t.Fatalf("SaveRunflow: %v", err)
	}
	runner := &scriptedWorkflowNodeRunner{outcomes: []WorkflowNodeResult{{Outcome: WorkflowNodeDone, Output: map[string]any{"files": float64(2)}}}}
	svc.SetWorkflowNodeRunner(runner)
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("first AdvanceRunflow: %v", err)
	}
	first, err := store.RunflowNodeByKey(ctx, run.ID, "c", "", 0)
	if err != nil {
		t.Fatalf("condition attempt 1: %v", err)
	}
	if first.Status != RunflowNodeFail {
		t.Fatalf("condition attempt 1 status = %q, want fail", first.Status)
	}
	before, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	if _, _, err := store.ApplyRunflowPatch(ctx, run.TaskID, run.ID, before.Revision, updateNodeExpressionPatch(t, before.Graph, "c", "build.output.files > 0")); err != nil {
		t.Fatalf("ApplyRunflowPatch: %v", err)
	}
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("second AdvanceRunflow: %v", err)
	}
	second, err := store.RunflowNodeByID(ctx, first.ID)
	if err != nil {
		t.Fatalf("recomputed condition: %v", err)
	}
	if second.Status != RunflowNodeSuccess || second.ExecutionGen != first.ExecutionGen+1 {
		t.Fatalf("recomputed condition status = %q, want success", second.Status)
	}
	after, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID(after): %v", err)
	}
	if after.SelectedRoutes["c"] != "pass" || after.NodeStates["hit"] != RunflowNodeSuccess {
		t.Fatalf("after repair route=%q hit=%q, want pass/success", after.SelectedRoutes["c"], after.NodeStates["hit"])
	}
}

func TestRunflowPatchRunningNodeAllowsModelOnlyAndRejectsPrompt(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-run-config", "run-run-config", twoAgentGraph())
	startWorkflowAgentNode(t, store, run.ID, "execute", "sess-execute")
	fresh, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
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
	if err := svc.PatchRunflowForRouter(ctx, root.ID, run.TaskID, run.ID, fresh.Revision, patch, "运行中换模型"); err != nil {
		t.Fatalf("PatchRunflowForRouter model-only: %v", err)
	}
	reloaded, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID(after model): %v", err)
	}
	updated, _ := workflowNodeByIDTopLevel(reloaded.Graph, "execute")
	if got, _ := updated.Params["model"].(string); got != "sonnet" {
		t.Fatalf("model = %q, want sonnet", got)
	}
	rows, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListRunflowNodes: %v", err)
	}
	executeRows := 0
	for _, row := range rows {
		if row.NodeID == "execute" {
			executeRows++
		}
	}
	if executeRows != 1 {
		t.Fatalf("model-only config created extra RunflowNode rows: %+v", rows)
	}

	prompt := cloneWorkflowNode(updated)
	params = map[string]any{}
	for k, v := range updated.Params {
		params[k] = v
	}
	params["prompt"] = "改掉运行中节点的提示词"
	prompt.Params = params
	patch = WorkflowPatch{Operations: []WorkflowPatchOperation{{ID: "op-2", Op: "update_future_node", Node: &prompt}}}
	err = svc.PatchRunflowForRouter(ctx, root.ID, run.TaskID, run.ID, reloaded.Revision, patch, "运行中改提示词")
	if err == nil || !strings.Contains(err.Error(), "frozen while running") {
		t.Fatalf("running prompt edit err = %v, want frozen while running", err)
	}
}

func TestEditRunflowSkippedNodeRequeuesInPlace(t *testing.T) {
	ctx := context.Background()
	svc, store, run, _ := newRunflowEditFixture(t)
	skipped := RunflowNode{ID: "nr-s1", RunID: run.ID, NodeID: "build", Status: RunflowNodeSkipped}
	if err := store.UpsertRunflowNode(ctx, skipped); err != nil {
		t.Fatalf("UpsertRunflowNode: %v", err)
	}
	run.NodeStates["build"] = RunflowNodeSkipped
	if err := store.SaveRunflow(ctx, run); err != nil {
		t.Fatalf("SaveRunflow: %v", err)
	}
	if _, err := svc.EditRunflowGraph(ctx, "root", run.TaskID, currentRunRevision(t, store, run.ID), runflowEditedGraph(t, WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "重新运行 skipped 节点"}})); err != nil {
		t.Fatalf("EditRunflowGraph skipped: %v", err)
	}
	assertEditedNodeRequeued(t, store, skipped)
}

func TestEditRunflowRollsBackWhenNodeResetFails(t *testing.T) {
	ctx := context.Background()
	svc, store, run, _ := newRunflowEditFixture(t)
	old := RunflowNode{ID: "failed", RunID: run.ID, NodeID: "build", Status: RunflowNodeFail, SessionKey: "bound"}
	must(t, store.UpsertRunflowNode(ctx, old), "seed")
	run.NodeStates["build"] = RunflowNodeFail
	must(t, store.SaveRunflow(ctx, run), "save")
	before, err := store.RunflowByID(ctx, run.ID)
	must(t, err, "before")
	for _, op := range []string{"INSERT", "UPDATE"} {
		_, err = store.db.ExecContext(ctx, `CREATE TRIGGER fail_reset_`+op+` BEFORE `+op+` ON runflow_nodes BEGIN SELECT RAISE(ABORT,'injected reset failure');END`)
		must(t, err, "inject")
	}
	_, err = svc.EditRunflowGraph(ctx, "root", run.TaskID, before.Revision, runflowEditedGraph(t, WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "edited"}}))
	if err == nil {
		t.Fatal("injected failure ignored")
	}
	after, err := store.RunflowByID(ctx, run.ID)
	must(t, err, "after")
	if before.Revision != after.Revision || !runflowJSONEqual(before.Graph, after.Graph) || after.NodeStates["build"] != RunflowNodeFail {
		t.Fatalf("partial graph commit %d -> %d", before.Revision, after.Revision)
	}
}
