package mindfs

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestProjectCorrectionRetriedEventFailureRollsBack(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "correction-atomic-task", "correction-atomic-run", agentGraph("worker"))
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeFail, map[string]any{"old": "evidence"}, time.Now(), WorkflowEventNodeFailed, nil); err != nil {
		t.Fatal(err)
	}
	row, err := store.RunflowNodeByID(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.db.ExecContext(ctx, `CREATE TRIGGER fail_correction_retry BEFORE INSERT ON runflow_events WHEN NEW.type='node_retried' BEGIN SELECT RAISE(ABORT,'injected retry failure'); END`); err != nil {
		t.Fatal(err)
	}
	ctx = context.WithValue(ctx, projectCorrectionFactKey{}, true)
	ctx = context.WithValue(ctx, projectRepairGateStateKey{}, &projectRepairGateState{})
	_, changed, err := store.createRetryRunflowNodeWithSessionMode(ctx, run, row, RouterSessionModeContinue, "bound")
	if err == nil || changed {
		t.Fatalf("requeue changed=%v err=%v", changed, err)
	}
	fresh, err := store.RunflowNodeByID(ctx, row.ID)
	if err != nil || fresh.Status != row.Status || fresh.ExecutionGen != row.ExecutionGen || fresh.Output["old"] != "evidence" {
		t.Fatalf("rollback row=%+v err=%v", fresh, err)
	}
	var n int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM runflow_events WHERE run_id=? AND type=?`, run.ID, projectCorrectionFactEvent).Scan(&n); err != nil || n != 0 {
		t.Fatalf("facts=%d err=%v", n, err)
	}
}

func TestProjectCorrectionRecoveryPreservesInstruction(t *testing.T) {
	for _, status := range []string{StatusPending, StatusRunning} {
		t.Run(status, func(t *testing.T) {
			ctx := context.Background()
			store, svc, run, root := newWorkflowCommentFixture(t, "correction-recovery-task", "correction-recovery-run", agentGraph("worker"))
			row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
			if err := store.FinishRunflowNode(ctx, row, RunflowNodeFail, nil, time.Now(), WorkflowEventNodeFailed, nil); err != nil {
				t.Fatal(err)
			}
			row, err := store.RunflowNodeByID(ctx, row.ID)
			if err != nil {
				t.Fatal(err)
			}
			row.Input = map[string]any{"project_correction": "fix evidence", "project_correction_gen": fmt.Sprint(row.ExecutionGen + 1)}
			correctionCtx := context.WithValue(ctx, projectCorrectionFactKey{}, true)
			correctionCtx = context.WithValue(correctionCtx, projectRepairGateStateKey{}, &projectRepairGateState{})
			row, changed, err := store.createRetryRunflowNodeWithSessionMode(correctionCtx, run, row, RouterSessionModeContinue, "bound")
			if err != nil || !changed {
				t.Fatalf("requeue=%+v changed=%v err=%v", row, changed, err)
			}
			if _, err := store.db.ExecContext(ctx, `UPDATE tasks SET status=? WHERE id=?`, status, run.TaskID); err != nil {
				t.Fatal(err)
			}
			drive := &workflowDrive{done: make(chan struct{})}
			svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): drive}
			plan, err := svc.recoverRunflowsOnStartup(ctx, root.ID, store, nil)
			if err != nil {
				t.Fatal(err)
			}
			fresh, err := store.RunflowNodeByID(ctx, row.ID)
			if err != nil || fresh.ExecutionGen != row.ExecutionGen || fresh.Input["project_correction"] != "fix evidence" || fresh.Input["project_correction_gen"] != fmt.Sprint(row.ExecutionGen) {
				t.Fatalf("node=%+v err=%v", fresh, err)
			}
			if drive.pending != (status == StatusRunning) || (len(plan.ResumeRunflowNodeIDs) != 0) != (status == StatusRunning) {
				t.Fatalf("wake=%v plan=%+v", drive.pending, plan)
			}
			if status == StatusRunning {
				if _, err := svc.recoverRunflowsOnStartup(ctx, root.ID, store, nil); err != nil {
					t.Fatal(err)
				}
				runner := &scriptedWorkflowNodeRunner{}
				svc.SetWorkflowNodeRunner(runner)
				for i := 0; i < 2; i++ {
					if _, err := svc.RunWorkflowNodeAttempt(ctx, store, run, run.Graph.Nodes[0], fresh); err != nil {
						t.Fatal(err)
					}
				}
				if runner.runCalls != 1 || runner.execs[0].RunflowNode.Input["project_correction"] != "fix evidence" {
					t.Fatalf("calls=%d executions=%+v", runner.runCalls, runner.execs)
				}
			}
		})
	}
}

func TestProjectCorrectionFullProjectRecoveryStaysQueued(t *testing.T) {
	f := dispatchExecFixture(t)
	occupied, target := "correction-full-busy", "correction-full-target"
	dispatchExecTasks(t, f, occupied, target)
	project := dispatchExecProjectOf(t, f, occupied)
	if err := f.svc.SetProjectExecLimit(f.ctx, f.root, project, 1); err != nil {
		t.Fatal(err)
	}
	if err := dispatchExecStart(t, f, occupied); err != nil {
		t.Fatal(err)
	}
	store := f.e.store
	run := &Runflow{ID: "correction-full-run", TaskID: target, Revision: 1, Graph: agentGraph("worker")}
	if err := store.CreateRunflowAndSetEngine(f.ctx, run); err != nil {
		t.Fatal(err)
	}
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	if err := store.FinishRunflowNode(f.ctx, row, RunflowNodeFail, nil, time.Now(), WorkflowEventNodeFailed, nil); err != nil {
		t.Fatal(err)
	}
	row, err := store.RunflowNodeByID(f.ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	row.Input = map[string]any{"project_correction": "keep this instruction", "project_correction_gen": fmt.Sprint(row.ExecutionGen + 1)}
	gate := &projectRepairGateState{}
	ctx := context.WithValue(context.WithValue(f.ctx, projectCorrectionFactKey{}, true), projectRepairGateStateKey{}, gate)
	saved, changed, err := store.createRetryRunflowNodeWithSessionMode(ctx, run, row, RouterSessionModeContinue, "bound")
	if err != nil || !changed || !gate.hit {
		t.Fatalf("saved=%+v changed=%v gate=%+v err=%v", saved, changed, gate, err)
	}
	if got := dispatchExecQueue(t, f); len(got) != 1 || got[0] != target {
		t.Fatalf("queue=%v", got)
	}
	drive := &workflowDrive{done: make(chan struct{})}
	f.svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(f.root, target): drive}
	plan, err := f.svc.recoverRunflowsOnStartup(f.ctx, f.root, store, nil)
	if err != nil || drive.pending || len(plan.ResumeRunflowNodeIDs) != 0 {
		t.Fatalf("plan=%+v wake=%v err=%v", plan, drive.pending, err)
	}
	fresh, err := store.RunflowNodeByID(f.ctx, saved.ID)
	if err != nil || fresh.ExecutionGen != saved.ExecutionGen || fresh.Input["project_correction"] != "keep this instruction" {
		t.Fatalf("row=%+v err=%v", fresh, err)
	}
	if dispatchExecStatus(t, f, target) != StatusPending {
		t.Fatal("queued correction started during recovery")
	}
}
