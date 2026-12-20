package kanban

import (
	"context"
	"testing"
	"time"
)

// seedAgentHistory 落一条任务真正执行过的 Agent 档。生产里 RunflowNode 的 agent/model
// 由执行层写入；这里直接落同一张表，避免先建 Run 撞「每任务至多一个活跃 Runflow」。
func seedAgentHistory(t *testing.T, tasks *TaskStore, taskID, agent, model string) {
	t.Helper()
	seedBuiltinRun(t, tasks, taskID, "run-"+taskID+"-hist", "2026-12-17T19:00:00Z", agent, model, RunflowNodeSuccess, "")
}

// seedBuiltinRun 落一条内置单节点 Run 及其 RunflowNode，铺「任务最近执行过什么」。
func seedBuiltinRun(t *testing.T, tasks *TaskStore, taskID, runID, at, agent, model, status, errMsg string) {
	t.Helper()
	ctx := context.Background()
	graph, err := marshalWorkflowJSON(builtinWorkflowGraph(TurnSelection{Agent: agent}, "seed"))
	if err != nil {
		t.Fatalf("marshal graph: %v", err)
	}
	if _, err := tasks.db.ExecContext(ctx,
		`INSERT INTO workflow_runs(id,task_id,version,revision,graph_json,node_states_json,node_outputs_json,selected_routes_json,loop_state_json,loop_exit_expr_json,created_at,updated_at,workflow_id)
		 VALUES(?,?,'',1,?,'{}','{}','{}','{}','{}',?,?,?)`,
		runID, taskID, graph, at, at, WorkflowBuiltInID); err != nil {
		t.Fatalf("seed run %s: %v", runID, err)
	}
	out := map[string]any{}
	if errMsg != "" {
		out["error"] = errMsg
	}
	if _, _, err := tasks.ClaimRunflowNode(ctx, RunflowNode{
		ID: runID + ":start::0:1", RunID: runID, NodeID: "start",
		Attempt: 1, Agent: agent, Model: model, Status: status, Output: out,
	}); err != nil {
		t.Fatalf("seed node run %s: %v", runID, err)
	}
}

// 不可重试的配置错误必须熔断：同一任务连续 2 次同类失败后不再开新 Run。
func TestNonRetryableTripped_AfterTwoSameErrors(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	seedBuiltinRun(t, f.tasks, "task-1", "run-f1", "2026-12-17T19:01:00Z", "claude", "", RunflowNodeFail, "agent required")
	seedBuiltinRun(t, f.tasks, "task-1", "run-f2", "2026-12-17T19:02:00Z", "claude", "", RunflowNodeFail, "agent required")

	if got := f.tasks.RecentSameFailure(ctx, "task-1"); got != "agent required" {
		t.Fatalf("recent same failure = %q, want agent required", got)
	}
}

// 没有同类失败时不熔断，任务照常能开 Run。
func TestNonRetryableTripped_FalseWithoutFailures(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	seedAgentHistory(t, f.tasks, "task-1", "claude", "sonnet")

	if got := f.tasks.RecentSameFailure(ctx, "task-1"); got != "" {
		t.Fatalf("recent same failure = %q, want empty", got)
	}
}

// 熔断生效时不再开新 Run：这是「一直开新」的止点。
func TestBeginBuiltInRun_TripsInsteadOfOpeningNewRun(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	f.service.SetWorkflowExecutor(&recordingWorkflowExecutor{done: make(chan struct{})})
	seedBuiltinRun(t, f.tasks, "task-1", "run-f1", "2026-12-17T19:01:00Z", "claude", "", RunflowNodeFail, "agent required")
	seedBuiltinRun(t, f.tasks, "task-1", "run-f2", "2026-12-17T19:02:00Z", "claude", "", RunflowNodeFail, "agent required")
	bindEngine(t, f.tasks, "task-1", "run-f2")

	before := countRuns(t, f.tasks, "task-1")
	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	agentAct, err := f.service.ensureAgentActivity(ctx, task, CommentWorkflowChoiceDisabled, nil)
	if err != nil {
		t.Fatalf("ensureAgentActivity: %v", err)
	}
	if _, err := f.service.beginBuiltInRun(ctx, task, "再来一轮", "act-x", agentAct, CommentWorkflowChoiceDisabled, TurnSelection{}); err != nil {
		t.Fatalf("beginBuiltInRun: %v", err)
	}
	if after := countRuns(t, f.tasks, "task-1"); after != before {
		t.Fatalf("runs = %d, want %d (tripped turn must not open a new Run)", after, before)
	}
	if st := activityStatus(t, f.service.activities, agentAct.ID); st != ActivityStatusFailed {
		t.Fatalf("agent activity status = %q, want failed", st)
	}
}

func bindEngine(t *testing.T, tasks *TaskStore, taskID, runID string) {
	t.Helper()
	ctx := context.Background()
	if _, err := tasks.db.ExecContext(ctx,
		`UPDATE workflow_runs SET node_states_json=? WHERE id=?`, `{"start":"fail"}`, runID); err != nil {
		t.Fatalf("terminalize run: %v", err)
	}
	if _, err := tasks.db.ExecContext(ctx,
		`INSERT INTO task_execution_engines(task_id,engine,workflow_run_id,updated_at) VALUES(?,?,?,?)
		 ON CONFLICT(task_id) DO UPDATE SET engine=excluded.engine, workflow_run_id=excluded.workflow_run_id`,
		taskID, EngineWorkflow, runID, "2026-12-17T19:02:00Z"); err != nil {
		t.Fatalf("bind engine: %v", err)
	}
}

func countRuns(t *testing.T, tasks *TaskStore, taskID string) int {
	t.Helper()
	runs, err := tasks.ListRunflowsForTask(context.Background(), taskID)
	if err != nil {
		t.Fatalf("ListRunflowsForTask: %v", err)
	}
	return len(runs)
}

func activityStatus(t *testing.T, store *ActivityStore, id string) string {
	t.Helper()
	act, err := store.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("Get activity: %v", err)
	}
	return act.Status
}

// 取消一轮 Run 会把无 run 行的 notify 节点也置成 cancelled；resume 只重开有 run 行的
// 节点，这个状态就留在 cancelled，投影随即判整个任务 cancelled（task #121 的 03:17 静默重取消）。
func TestRestoreNoRunCancelledNodeStates_OnlyTouchesNoRunNodes(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	run := seedRunWithStates(t, f.tasks, map[string]string{"notify": RunflowNodeCancelled, "agent": RunflowNodeCancelled})

	moved, err := f.tasks.RestoreNoRunCancelledNodeStates(ctx, run, map[string]bool{"agent": true}, "resume")
	if err != nil {
		t.Fatalf("RestoreNoRunCancelledNodeStates: %v", err)
	}
	if !moved {
		t.Fatal("moved = false, want true")
	}
	if got := run.NodeStates["notify"]; got != RunflowNodePending {
		t.Fatalf("notify = %q, want pending", got)
	}
	if got := run.NodeStates["agent"]; got != RunflowNodeCancelled {
		t.Fatalf("agent = %q, want cancelled (has a run row)", got)
	}
}

// 没有遗留 cancelled 状态时不改库，避免白推 revision 撞正在跑的 driver。
func TestRestoreNoRunCancelledNodeStates_NoopWhenNothingCancelled(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	run := seedRunWithStates(t, f.tasks, map[string]string{"notify": RunflowNodePending})

	moved, err := f.tasks.RestoreNoRunCancelledNodeStates(ctx, run, nil, "resume")
	if err != nil {
		t.Fatalf("RestoreNoRunCancelledNodeStates: %v", err)
	}
	if moved {
		t.Fatal("moved = true, want false")
	}
}

// seedRunWithStates 落一条带 graph 与指定 NodeStates 的 Run，用于还原类测试。
func seedRunWithStates(t *testing.T, tasks *TaskStore, states map[string]string) *Runflow {
	t.Helper()
	ctx := context.Background()
	graph := WorkflowDefinition{Nodes: []WorkflowNode{
		{ID: "notify", Kind: NodeKindNotify},
		{ID: "agent", Kind: NodeKindAgent, Params: map[string]any{"agent": "claude"}},
	}}
	run := &Runflow{
		ID: "run-restore-" + time.Now().UTC().Format("150405.000000"), TaskID: "task-restore",
		WorkflowID: WorkflowBuiltInID, Revision: 1, Graph: graph,
		NodeStates: states, NodeOutputs: map[string]map[string]any{},
		SelectedRoutes: map[string]string{}, LoopState: map[string]*LoopState{},
		LoopExitExpr: map[string]string{},
	}
	if err := tasks.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateRunflowAndSetEngine: %v", err)
	}
	return run
}
