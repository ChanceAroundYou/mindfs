package kanban

import (
	"context"
	"testing"
)

// 投影只在节点收尾时写，所以节点在跑的那段时间它停在上一次结论上（#59）。
// router_reconcile_node_state 把投影对齐回行事实，且不碰行、不改任务状态。
func TestReconcileNodeStateAlignsProjectionToTheRow(t *testing.T) {
	ctx := context.Background()
	svc, _, store, task, run := newRuntimeHarness(t, agentGraph("build"), "run-reconcile-drift")
	upsertBriefAttempt(t, store, run.ID, "build", 1, RunflowNodeRunning, "sess-1")
	if err := store.SaveRunflow(t.Context(), run); err != nil {
		t.Fatal(err)
	}

	report, err := svc.ReconcileNodeStateForRouter(ctx, task.RootID, task.ID, "build", "brief 显示 pending，行在跑")
	if err != nil {
		t.Fatalf("ReconcileNodeStateForRouter: %v", err)
	}
	if len(report.Changed) != 0 {
		t.Fatalf("changed = %+v, canonical state needs no repair", report.Changed)
	}
	reloaded, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	if got := reloaded.NodeStates["build"]; got != RunflowNodeRunning {
		t.Fatalf("projection = %q, want running", got)
	}
	row, err := store.RunflowNodeByKey(ctx, run.ID, "build", "", 0)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	if row.Status != RunflowNodeRunning || row.SessionKey != "sess-1" {
		t.Fatalf("row = %s/%s, want the row untouched", row.Status, row.SessionKey)
	}
	after, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if after.Status != task.Status {
		t.Fatalf("task status = %q, want %q: reconciling a projection is not a task transition", after.Status, task.Status)
	}
}

// 校验层只要求目标是本轮的节点；「有没有行可依据」由 apply 层带理由回报。
func TestReconcileActionRequiresAnOpenNode(t *testing.T) {
	obs := &SupervisionObservation{RunID: "run-reconcile-validate", OpenNodes: []SupervisionNodeState{{NodeID: "build"}}}
	brief := &SituationBrief{Supervision: obs}
	if err := validateReconcileAction(brief, obs, RouterAction{Kind: RouterActionReconcileNodeState}); err != nil {
		t.Fatalf("whole-run reconcile: %v", err)
	}
	if err := validateReconcileAction(brief, obs, RouterAction{Kind: RouterActionReconcileNodeState, NodeID: "build"}); err != nil {
		t.Fatalf("open node: %v", err)
	}
	if err := validateReconcileAction(brief, obs, RouterAction{Kind: RouterActionReconcileNodeState, NodeID: "ghost"}); err == nil {
		t.Fatal("want a refusal for a node that is not part of this run")
	}
}

// 校正不得把被取代的 Run 复活：投影冻成 cancelled 而行还停在上一轮时只回报理由。
func TestReconcileNodeStateKeepsSupersededProjection(t *testing.T) {
	ctx := context.Background()
	svc, _, store, task, run := newRuntimeHarness(t, agentGraph("build"), "run-reconcile-superseded")
	upsertBriefAttempt(t, store, run.ID, "build", 1, RunflowNodePending, "sess-1")
	if _, err := store.db.Exec(`UPDATE runflow_nodes SET status=? WHERE run_id=? AND node_id=?`, RunflowNodeCancelled, run.ID, "build"); err != nil {
		t.Fatal(err)
	}

	report, err := svc.ReconcileNodeStateForRouter(ctx, task.RootID, task.ID, "", "对齐投影")
	if err != nil {
		t.Fatalf("ReconcileNodeStateForRouter: %v", err)
	}
	if len(report.Changed) != 0 {
		t.Fatalf("changed = %+v, want none: a superseded run stays frozen", report.Changed)
	}
	if len(report.Skipped) != 1 {
		t.Fatalf("skipped = %+v, want the frozen node reported", report.Skipped)
	}
	reloaded, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	if got := reloaded.NodeStates["build"]; got != RunflowNodeCancelled {
		t.Fatalf("projection = %q, want cancelled", got)
	}
}
