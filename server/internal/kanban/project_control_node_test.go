package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func (f *lcCloseoutFixture) controlCard(t *testing.T, op string) PendingAsk {
	t.Helper()
	return f.request(t, "control_node", map[string]any{"node_run_id": "node-closeout", "operation": op, "instruction": "核对第二组结果"}, true)
}

func TestProjectControlNode(t *testing.T) {
	for _, mode := range []string{"send", "stale", "wrong_status", "resume", "interrupt_stale", "reconcile", "interrupt", "timeout", "failed"} {
		t.Run(mode, func(t *testing.T) {
			f := newLCCloseout(t)
			ctx := context.Background()
			status := "running"
			if mode == "resume" {
				status = "fail"
			}
			if mode == "wrong_status" || mode == "reconcile" {
				status = "success"
			}
			if _, err := f.store.db.ExecContext(ctx, "UPDATE runflow_nodes SET status=?,session_key='session-A' WHERE id='node-closeout'", status); err != nil {
				t.Fatal(err)
			}
			op := "send"
			switch mode {
			case "interrupt_stale", "interrupt", "timeout", "failed":
				op = "interrupt"
			case "resume", "reconcile":
				op = mode
			}
			if mode == "wrong_status" {
				a := projectCloseoutArgs{TaskID: f.tasks["task-a"], RunID: "run-closeout", NodeRunID: "node-closeout"}
				if json.Unmarshal([]byte(`{"operation":"send","instruction":"test"}`), &a) != nil {
					t.Fatal("args")
				}
				if _, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.rootID, "control_node", a); err == nil {
					t.Fatal("accepted completed node")
				}
				return
			}
			c := &lcRaceCanceller{onCancel: func(c context.Context, n RunflowNode) error {
				if _, ok := c.Deadline(); !ok || n.ID != "node-closeout" || n.SessionKey != "session-A" {
					t.Fatal("incorrect target or no deadline")
				}
				if mode == "timeout" {
					return context.DeadlineExceeded
				}
				if mode == "failed" {
					return errors.New("worker unavailable")
				}
				return nil
			}}
			f.svc.WorkflowNodeCancellerPort = c
			card := f.controlCard(t, op)
			if card.ActionKind != "project.control_node" {
				t.Fatal(card.ActionKind)
			}
			var n int
			count := func() int {
				if err := f.store.db.QueryRowContext(ctx, "SELECT count(*) FROM message_queue WHERE task_id=? AND body=?", f.tasks["task-a"], "核对第二组结果").Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			if count() != 0 {
				t.Fatal("message before approval")
			}
			if mode == "stale" || mode == "interrupt_stale" {
				if _, err := f.store.db.ExecContext(ctx, "UPDATE runflow_nodes SET execution_gen=execution_gen+1 WHERE id='node-closeout'"); err != nil {
					t.Fatal(err)
				}
				_, err := f.svc.ResumeApprovedProjectAction(ctx, claimResume(t, f.life, card))
				if !errors.Is(err, ErrProjectActionSubmitConflict) || count() != 0 {
					t.Fatalf("stale approval: %v", err)
				}
				return
			}
			if c.count() != 0 {
				t.Fatal("interrupt before approval")
			}
			if mode == "timeout" || mode == "failed" {
				ask := claimResume(t, f.life, card)
				for range 2 {
					if res, err := f.svc.ResumeApprovedProjectAction(ctx, ask); err == nil || res.Processed || c.count() != 1 {
						t.Fatalf("false success/replay: %+v %v calls=%d", res, err, c.count())
					}
				}
				return
			}
			f.approve(t, card)
			switch mode {
			case "interrupt":
				if c.count() != 1 {
					t.Fatalf("interrupt calls=%d", c.count())
				}
			case "resume":
				row, err := f.store.RunflowNodeByID(ctx, "node-closeout")
				if err != nil || row.ExecutionGen != 1 || row.Status != RunflowNodePending {
					t.Fatalf("resume: %+v %v", row, err)
				}
			case "reconcile":
				run, err := f.store.RunflowForTask(ctx, f.tasks["task-a"])
				if err != nil || run.NodeStates["build"] != RunflowNodeSuccess {
					t.Fatalf("reconcile: %+v %v", run, err)
				}
			case "send":
				if count() != 1 {
					t.Fatalf("expected one delivery, got %d", n)
				}
			}
		})
	}
}
