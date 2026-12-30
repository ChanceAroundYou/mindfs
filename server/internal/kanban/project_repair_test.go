package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestProjectRepairReopensSameNodeWithInstruction(t *testing.T) {
	ctx := context.Background()
	for _, status := range []string{RunflowNodeSuccess, RunflowNodeFail, RunflowNodeCancelled} {
		t.Run(status, func(t *testing.T) {
			store, svc, run, root := newWorkflowCommentFixture(t, "repair-task", "repair-run", agentGraph("worker"))
			row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
			if err := store.FinishRunflowNode(ctx, row, status, map[string]any{"summary": "old"}, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
				t.Fatal(err)
			}
			_, err := store.db.ExecContext(ctx, `INSERT INTO pending_asks(id,task_id,source,kind,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`, "approval", run.TaskID, "action_gate", "approval", "executing", "now", "now")
			if err != nil {
				t.Fatal(err)
			}
			svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): {done: make(chan struct{})}}
			got, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "修正结果")
			if err != nil {
				t.Fatal(err)
			}
			if got.ID != row.ID || got.RunID != run.ID || got.ExecutionGen != row.ExecutionGen+1 || got.SessionKey != "bound" {
				t.Fatalf("reopened row = %+v", got)
			}
			if got.Input["project_correction"] != "修正结果" || got.Input["project_correction_gen"] != fmt.Sprint(got.ExecutionGen) {
				t.Fatalf("instruction = %+v", got.Input)
			}
			if p, err := withProjectCorrectionForExecution(ctx, store, got, "prompt"); err != nil || !strings.Contains(p, "修正结果") || !strings.Contains(p, "本代执行指令") {
				t.Fatalf("prompt = %q", p)
			}
			if _, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "修正结果"); !errors.Is(err, ErrRunflowNodeNotActionable) {
				t.Fatalf("duplicate error = %v", err)
			}
			runs, err := store.ListRunflowsForTask(ctx, run.TaskID)
			if err != nil || len(runs) != 1 {
				t.Fatalf("runs = %v, %v", runs, err)
			}
		})
	}
}

func TestProjectRepairRejectsUnsafeTargets(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, taskStatus, runID, instruction string
		settle                               bool
	}{
		{"active", StatusPending, "repair-run", "fix", false},
		{"terminal", StatusSuccess, "repair-run", "fix", true},
		{"cancelled task", StatusCancelled, "repair-run", "fix", true},
		{"other run", StatusPending, "other", "fix", true},
		{"empty instruction", StatusPending, "repair-run", " ", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, svc, run, root := newWorkflowCommentFixture(t, "repair-task", "repair-run", agentGraph("worker"))
			row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
			if tc.settle {
				if err := store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.UpdateTaskStatus(ctx, run.TaskID, tc.taskStatus, false); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, tc.runID, row.ID, tc.instruction); !errors.Is(err, ErrRunflowNodeNotActionable) {
				t.Fatalf("error = %v", err)
			}
			fresh, err := store.RunflowNodeByID(ctx, row.ID)
			if err != nil || fresh.ExecutionGen != row.ExecutionGen {
				t.Fatalf("row = %+v, %v", fresh, err)
			}
		})
	}
}

func TestProjectRepairTransactionRejectsStalePreflight(t *testing.T) {
	ctx := context.Background()
	for _, change := range []string{"terminal", "sealed", "confirmed", "binding", "open node", "question"} {
		t.Run(change, func(t *testing.T) {
			store, svc, run, root := newWorkflowCommentFixture(t, "repair-task", "repair-run", agentGraph("worker", "other"))
			if err := MigrateStopScopeSchema(store.db); err != nil {
				t.Fatal(err)
			}
			row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
			if err := store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
				t.Fatal(err)
			}
			row, err := svc.preflightProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "fix")
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "terminal":
				err = store.UpdateTaskStatus(ctx, run.TaskID, StatusSuccess, true)
			case "sealed", "confirmed":
				_, err = store.db.ExecContext(ctx, `INSERT INTO stop_scopes(scope_id,root_id,task_id,kind,state,terminal,created_at,updated_at) VALUES(?,?,?,?,?,1,?,?)`, "scope", root.ID, run.TaskID, "complete_task", change, "now", "now")
			case "binding":
				_, err = store.db.ExecContext(ctx, `UPDATE task_execution_engines SET runflow_id=? WHERE task_id=?`, "another", run.TaskID)
			case "question":
				_, err = store.db.ExecContext(ctx, `INSERT INTO pending_asks(id,task_id,source,kind,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`, "ask", run.TaskID, "router", "question", "pending", "now", "now")
			case "open node":
				_, _, err = store.ClaimRunflowNode(ctx, RunflowNode{ID: "other-row", RunID: run.ID, NodeID: "other", Status: RunflowNodePending})
			}
			if err != nil {
				t.Fatal(err)
			}
			guardCtx := context.WithValue(ctx, projectRepairGuardKey{}, true)
			_, won, err := store.createRetryRunflowNodeWithSessionMode(guardCtx, run, row, RouterSessionModeContinue, "bound")
			if won || !errors.Is(err, ErrRunflowNodeNotActionable) {
				t.Fatalf("won=%v error=%v", won, err)
			}
			fresh, err := store.RunflowNodeByID(ctx, row.ID)
			if err != nil || fresh.Status != RunflowNodeSuccess || fresh.ExecutionGen != row.ExecutionGen {
				t.Fatalf("rollback row=%+v err=%v", fresh, err)
			}
		})
	}
}

func TestProjectRepairBlockedDependency(t *testing.T) {
	for _, tc := range []struct {
		name, wait, outcome, question string
		allow                         bool
	}{
		{"resolved dependency", "", "blocked", "", true},
		{"approval", RunflowNodePendingReasonAwaitingApproval, "blocked", "", false},
		{"question", RunflowNodePendingReasonAwaitingAnswer, "blocked", "why", false},
		{"hidden question", "", "blocked", "why", false},
		{"user", RunflowNodePendingReasonAwaitingUser, "blocked", "", false},
		{"reconcile", RunflowNodePendingReasonRecoveryRequired, "blocked", "", false},
		{"no result", "", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store, svc, run, root := newWorkflowCommentFixture(t, "repair-task", "repair-run", agentGraph("worker"))
			row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
			row.PendingReason = tc.wait
			out := map[string]any{"outcome": tc.outcome, "reason": "needs verified baseline"}
			if tc.question != "" {
				out["question"] = tc.question
			}
			must(t, store.FinishRunflowNode(ctx, row, RunflowNodePending, out, time.Now(), WorkflowEventNodeBlocked, nil), "block")
			svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): {done: make(chan struct{})}}
			got, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "verified baseline")
			if !tc.allow {
				if !errors.Is(err, ErrRunflowNodeNotActionable) {
					t.Fatalf("unexpected repair: %+v %v", got, err)
				}
				return
			}
			must(t, err, "resume blocked worker")
			if got.SessionKey != "bound" || got.ID != row.ID || got.ExecutionGen != row.ExecutionGen+1 || got.Input["project_correction"] != "verified baseline" || got.Input["project_correction_gen"] != fmt.Sprint(got.ExecutionGen) {
				t.Fatalf("wrong resumed worker: %+v", got)
			}
			if _, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "verified baseline"); !errors.Is(err, ErrRunflowNodeNotActionable) {
				t.Fatalf("replay: %v", err)
			}
		})
	}
}

func TestProjectRepairBlockedTransactionRejectsChangedEvidence(t *testing.T) {
	for _, change := range []string{"approval", "output", "question", "open node"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			store, svc, run, root := newWorkflowCommentFixture(t, "repair-task", "repair-run", agentGraph("worker", "other"))
			row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
			out := map[string]any{"outcome": "blocked", "reason": "needs baseline"}
			must(t, store.FinishRunflowNode(ctx, row, RunflowNodePending, out, time.Now(), WorkflowEventNodeBlocked, nil), "block")
			row, err := svc.preflightProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "verified baseline")
			must(t, err, "preflight")
			switch change {
			case "approval":
				_, err = store.db.ExecContext(ctx, "UPDATE runflow_nodes SET pending_reason=? WHERE id=?", RunflowNodePendingReasonAwaitingApproval, row.ID)
			case "output":
				_, err = store.db.ExecContext(ctx, "UPDATE runflow_nodes SET output_json=json_set(output_json,'$.summary','new evidence') WHERE id=?", row.ID)
			case "question":
				_, err = store.db.ExecContext(ctx, `INSERT INTO pending_asks(id,task_id,source,kind,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`, "q", run.TaskID, "router", "question", "pending", "now", "now")
			case "open node":
				_, _, err = store.ClaimRunflowNode(ctx, RunflowNode{ID: "other-row", RunID: run.ID, NodeID: "other", Status: RunflowNodePending})
			}
			must(t, err, "change")
			guardCtx := context.WithValue(ctx, projectRepairGuardKey{}, true)
			_, won, err := store.createRetryRunflowNodeWithSessionMode(guardCtx, run, row, RouterSessionModeContinue, "bound")
			if won || !errors.Is(err, ErrRunflowNodeNotActionable) {
				t.Fatalf("won=%v err=%v", won, err)
			}
			fresh, err := store.RunflowNodeByID(ctx, row.ID)
			if err != nil || fresh.ExecutionGen != row.ExecutionGen || fresh.Output["outcome"] != "blocked" || fresh.SessionKey != "bound" {
				t.Fatalf("fresh=%+v err=%v", fresh, err)
			}
		})
	}
}
