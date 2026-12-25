package kanban

import (
	"testing"
)

// Project Router 8b（G-WTQ）：切换前必须确认权威任务、Run 与节点都不在途。
func lcCutoverTestQuiescence(t *testing.T) {
	t.Run("任务运行中阻挡切换", func(t *testing.T) {
		e := lcCutoverNewEnv(t).setup(StatusRunning)
		co := e.co()
		if _, err := co.Freeze(e.ctx, e.req(e.binding, 0)); err != nil {
			t.Fatal(err)
		}
		_, err := co.SwitchToProject(e.ctx, e.req(e.binding, 1))
		lcCutoverExpectErr(t, "switch while task running", err, ErrProjectCutoverPendingEffects)
		lcCutoverSetTaskStatus(t, e.store, lcCutoverTaskID, StatusPending)
		if _, err := co.SwitchToProject(e.ctx, e.req(e.binding, 1)); err != nil {
			t.Fatalf("switch after task settled: %v", err)
		}
	})

	t.Run("工作流节点未终结阻挡切换", func(t *testing.T) {
		e := lcCutoverNewEnv(t).setup(StatusPending)
		co := e.co()
		lcCutoverAddRun(t, e.store, lcCutoverTaskID, "run-cut-pending", RunflowNodePending)
		if _, err := co.Freeze(e.ctx, e.req(e.binding, 0)); err != nil {
			t.Fatal(err)
		}
		_, err := co.SwitchToProject(e.ctx, e.req(e.binding, 1))
		lcCutoverExpectErr(t, "switch with pending node", err, ErrProjectCutoverPendingEffects)
		run, err := e.store.RunflowByID(e.ctx, "run-cut-pending")
		if err != nil {
			t.Fatalf("RunflowByID: %v", err)
		}
		run.NodeStates["agent-1"] = RunflowNodeSuccess
		if err := e.store.SaveRunflow(e.ctx, run); err != nil {
			t.Fatalf("SaveRunflow: %v", err)
		}
		if err := e.store.UpsertRunflowNode(e.ctx, RunflowNode{
			ID: "run-cut-pending:agent-1::1:1", RunID: run.ID, NodeID: "agent-1",
			Status: RunflowNodeSuccess,
		}); err != nil {
			t.Fatalf("UpsertRunflowNode success: %v", err)
		}
		if _, err := co.SwitchToProject(e.ctx, e.req(e.binding, 1)); err != nil {
			t.Fatalf("switch after node terminal: %v", err)
		}
	})

	t.Run("绑定Run缺失或引擎未知保守拒绝", func(t *testing.T) {
		e := lcCutoverNewEnv(t).setup(StatusPending)
		if _, err := e.store.db.ExecContext(e.ctx, `
INSERT INTO task_execution_engines(task_id, engine, runflow_id, updated_at)
VALUES (?, ?, ?, '2026-12-25T00:00:00Z')`, lcCutoverTaskID, EngineWorkflow, "run-missing"); err != nil {
			t.Fatal(err)
		}
		co := e.co()
		if _, err := co.Freeze(e.ctx, e.req(e.binding, 0)); err != nil {
			t.Fatal(err)
		}
		_, err := co.SwitchToProject(e.ctx, e.req(e.binding, 1))
		lcCutoverExpectErr(t, "switch with missing bound run", err, ErrProjectCutoverEvidenceMissing)
		co = e.reopen()
		_, err = co.SwitchToProject(e.ctx, e.req(e.binding, 1))
		lcCutoverExpectErr(t, "missing bound run after restart", err, ErrProjectCutoverEvidenceMissing)

		e2 := lcCutoverNewEnv(t).setup(StatusPending)
		if _, err := e2.store.db.ExecContext(e2.ctx, `
INSERT INTO task_execution_engines(task_id, engine, runflow_id, updated_at)
VALUES (?, 'mystery-engine', '', '2026-12-25T00:00:00Z')`, lcCutoverTaskID); err != nil {
			t.Fatal(err)
		}
		co2 := e2.co()
		if _, err := co2.Freeze(e2.ctx, e2.req(e2.binding, 0)); err != nil {
			t.Fatal(err)
		}
		_, err = co2.SwitchToProject(e2.ctx, e2.req(e2.binding, 1))
		lcCutoverExpectErr(t, "switch with unknown engine", err, ErrProjectCutoverEvidenceMissing)
	})
}
