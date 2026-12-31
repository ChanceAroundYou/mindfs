package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Simulate an interrupt whose result was lost, followed by an independent
// cancellation. Neither inspection nor disposition may call the worker again.
func orphanedNodeControl(t *testing.T) (*lcCloseoutFixture, PendingAsk, *lcRaceCanceller) {
	return cancelledControlFixture(t, false)
}

func cancelledControlFixture(t *testing.T, interrupted bool) (*lcCloseoutFixture, PendingAsk, *lcRaceCanceller) {
	t.Helper()
	ctx := t.Context()
	f := forceCloseFixture(t, "task-a")
	_, err := f.store.db.ExecContext(ctx, "UPDATE runflow_nodes SET status='running',execution_gen=3,session_key='session-A' WHERE id='node-closeout'")
	must(t, err, "running")
	c := &lcRaceCanceller{onCancel: func(context.Context, RunflowNode) error { return context.DeadlineExceeded }}
	f.svc.WorkflowNodeCancellerPort = c
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name == "project_control_node" {
				_, failure := lcInvokeActionTool(ctx, tool, map[string]any{"task_id": f.tasks["task-a"], "run_id": f.runID, "operation": "interrupt", "node_run_id": "node-closeout", "instruction": "interrupt old worker", "action_seq": 0})
				if failure == nil || c.count() != 1 {
					return fmt.Errorf("expected uncertain delivery: %v", failure)
				}
				return nil
			}
		}
		return errors.New("missing control tool")
	}
	f.postAndServe(t, "lost-control", "中断原节点")
	a, err := scanPendingAsk(f.store.db.QueryRowContext(ctx, "SELECT "+pendingAskColumns+" FROM pending_asks WHERE action_kind='project.control_node' AND status='execution_unknown'"))
	must(t, err, "control unknown")
	row, err := f.store.RunflowNodeByID(ctx, "node-closeout")
	must(t, err, "target")
	run, err := f.store.RunflowForTask(ctx, a.TaskID)
	must(t, err, "run")
	if interrupted {
		scope := StopScope{ScopeID: "terminal:" + a.TaskID, RootID: f.rootID, TaskID: a.TaskID,
			Kind: stopScopeKindTerminal, State: StopScopeStateSealed, Terminal: true, TerminalStatus: StatusSuccess,
			Actor: "operator", Reason: "old completion", ResultJSON: "{}"}
		must(t, writeStopScope(ctx, f.store.db, scope), "interrupted completion")
		_, err = f.svc.abortWorkflowAttemptForStopScope(ctx, f.store, row, scope.ScopeID)
		if !errors.Is(err, ErrStopScopeSealed) {
			t.Fatal(err)
		}
		must(t, reconcileInterruptedTerminalScope(ctx, f.store, a.TaskID), "startup")
		return f, a, c
	}
	ok, err := f.store.CancelRunflowNodeProjected(ctx, run, row, "independent cancellation")
	if err != nil || !ok {
		t.Fatalf("cancel %v %v", ok, err)
	}
	return f, a, c
}

func TestForceCloseInterruptedTerminalControl(t *testing.T) {
	for name, mutation := range map[string]string{
		"parked":                "",
		"cancelled decision":    "UPDATE stop_scopes SET terminal_status='cancelled' WHERE terminal=1",
		"unconfirmed resources": `UPDATE stop_scopes SET result_json='{"unconfirmed_resources":["job"]}' WHERE terminal=1`,
		"other cancellation":    `UPDATE runflow_events SET payload_json='{}' WHERE type='node_cancelled'`,
		"unsettled writer":      `UPDATE project_task_cutover_claims SET state='claimed' WHERE state='unknown'`,
		"rollback":              `CREATE TRIGGER fail_prior BEFORE INSERT ON task_events WHEN NEW.type='project_prior_terminal_seal' BEGIN SELECT RAISE(ABORT,'failed audit'); END`,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f, a, c := cancelledControlFixture(t, true)
			if mutation != "" {
				_, err := f.store.db.ExecContext(ctx, mutation)
				must(t, err, "inject")
			}
			task, err := f.store.GetTask(ctx, a.TaskID)
			must(t, err, "parked")
			if task.Status != StatusPending || task.LastError == "" {
				t.Fatalf("not parked: %+v", task)
			}
			reply, err := forceCloseInvoke(t, f, "task-a", nil)
			after, e := f.store.GetTask(ctx, a.TaskID)
			must(t, e, "read back")
			old, e := f.life.GetTaskApproval(ctx, a.ID)
			must(t, e, "control")
			if old.Status != PendingAskStatusExecutionUnknown || c.count() != 1 {
				t.Fatal("old action changed or replayed")
			}
			var audits int
			must(t, f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM task_events WHERE task_id=? AND type='project_prior_terminal_seal' AND json_extract(payload_json,'$.scope.reason')='old completion'`, a.TaskID).Scan(&audits), "audit")
			if mutation != "" {
				if err == nil && reply.Processed || after.Status != StatusPending || after.ArchivedAt != "" || audits != 0 {
					t.Fatalf("unsafe close: %+v %v", reply, err)
				}
				return
			}
			if err != nil || !reply.Processed || after.Status != StatusSuccess || after.ArchivedAt == "" || after.LastError != "" || audits != 1 {
				t.Fatalf("close failed: %+v %v audit=%d task=%+v", reply, err, audits, after)
			}
		})
	}
}

func TestForceCloseCancelledControl(t *testing.T) {
	ctx := t.Context()
	f, a, c := orphanedNodeControl(t)
	task, err := f.store.GetTask(ctx, a.TaskID)
	must(t, err, "read task")
	run, err := projectBoundRun(ctx, f.store, a.TaskID)
	must(t, err, "read run")
	out := map[string]any{}
	must(t, projectDispositionReadout(ctx, f.svc, f.store, task, run, out), "inspect")
	info := out["force_close"].(map[string]any)
	raw, _ := json.Marshal(info["cancelled_target_controls"])
	if info["state"] != "idle" || !strings.Contains(string(raw), a.ID) {
		t.Fatalf("orphan still blocks: %v", info)
	}
	if err := dispositionQuiet(ctx, f.store.db, a.TaskID); !errors.Is(err, ErrWorkflowTurnActive) {
		t.Fatalf("ordinary cancellation inadvertently relaxed: %v", err)
	}
	reply, err := forceCloseInvoke(t, f, "task-a", nil)
	if err != nil || !reply.Processed {
		t.Fatalf("force_close: %+v %v", reply, err)
	}
	after, err := f.life.GetTaskApproval(ctx, a.ID)
	must(t, err, "original approval")
	if after.Status != PendingAskStatusExecutionUnknown || after.ExecutionUnknownReason != a.ExecutionUnknownReason || after.ExecutionClaimToken != a.ExecutionClaimToken || c.count() != 1 {
		t.Fatal("replayed or rewrote uncertain control")
	}
	var payload string
	must(t, f.store.db.QueryRowContext(ctx, "SELECT payload_json FROM task_events WHERE task_id=? AND type='project_disposition'", a.TaskID).Scan(&payload), "audit")
	var state string
	must(t, f.store.db.QueryRowContext(ctx, "SELECT state FROM project_task_cutover_claims WHERE task_id=? AND effect_id=?", a.TaskID, a.ActionPayload["action_id"]).Scan(&state), "unknown claim")
	if state != "unknown" {
		t.Fatalf("overwrote previous claim: %s", state)
	}
	if !strings.Contains(payload, a.ID) || !strings.Contains(payload, "execution_unknown") || !strings.Contains(payload, "cancel_seq") {
		t.Fatalf("missing audit: %s", payload)
	}
}

func TestForceCloseCancelledControlGuards(t *testing.T) {
	for name, query := range map[string]string{
		"worker restarted":       "UPDATE runflow_nodes SET status='running'",
		"new attempt":            "UPDATE runflow_nodes SET execution_gen=execution_gen+1",
		"missing cancellation":   "UPDATE runflow_events SET type='node_restored' WHERE type='node_cancelled'",
		"old cancellation":       "UPDATE pending_asks SET execution_claimed_at='2099-01-01T00:00:00.000000000Z' WHERE action_kind='project.control_node'",
		"wrong account":          "UPDATE pending_asks SET user_id='other',decided_user_id='other' WHERE action_kind='project.control_node'",
		"different operation":    "UPDATE pending_asks SET action_kind='project.control_run' WHERE action_kind='project.control_node'",
		"concurrent writer":      "UPDATE project_task_cutover_claims SET state='claimed' WHERE state='unknown'",
		"mismatched claim":       "UPDATE project_task_cutover_claims SET binding_hash='other' WHERE state='unknown'",
		"interrupt still active": "UPDATE project_interrupt_actions SET state='interrupting'",
		"mismatched snapshot":    "UPDATE project_action_snapshots SET payload_json='{}'",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f, a, c := orphanedNodeControl(t)
			res, err := f.store.db.ExecContext(ctx, query)
			must(t, err, "simulate changed facts")
			if n, _ := res.RowsAffected(); n < 1 {
				t.Fatal("fixture unchanged")
			}
			task, err := f.store.GetTask(ctx, a.TaskID)
			must(t, err, "read")
			if _, err = forceCloseIdle(ctx, f.svc, f.store, task); err == nil {
				t.Fatal("unsafe exception")
			}
			reply, err := forceCloseInvoke(t, f, "task-a", nil)
			if err == nil && reply.Processed {
				t.Fatal("unsafe disposition")
			}
			task, err = f.store.GetTask(ctx, a.TaskID)
			must(t, err, "read after")
			if task.Status != StatusPending || task.ArchivedAt != "" || c.count() != 1 {
				t.Fatal("task mutated or control replayed")
			}
		})
	}
}

func TestForceCloseCancelledControlRollback(t *testing.T) {
	ctx := t.Context()
	f, a, c := orphanedNodeControl(t)
	_, err := f.store.db.ExecContext(ctx, `CREATE TRIGGER fail_control_audit BEFORE INSERT ON task_events
 WHEN NEW.type='project_disposition' BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`)
	must(t, err, "inject audit failure")
	if reply, err := forceCloseInvoke(t, f, "task-a", nil); err == nil || reply.Processed {
		t.Fatalf("unlogged close accepted: %v %v", reply, err)
	}
	task, err := f.store.GetTask(ctx, a.TaskID)
	must(t, err, "task")
	after, err := f.life.GetTaskApproval(ctx, a.ID)
	must(t, err, "unknown control")
	if task.ArchivedAt != "" || task.Status != StatusPending || after.Status != PendingAskStatusExecutionUnknown || c.count() != 1 {
		t.Fatal("partial disposition or replay")
	}
	var records int
	must(t, f.store.db.QueryRowContext(ctx, "SELECT count(*) FROM task_events WHERE task_id=? AND type IN ('project_disposition','project_effect','archived','completed')", a.TaskID).Scan(&records), "no partial audit")
	if records != 0 {
		t.Fatalf("partial audit records=%d", records)
	}
}
