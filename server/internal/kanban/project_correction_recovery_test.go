package kanban

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestProjectCorrectionStartedUnboundRecovery(t *testing.T) {
	for _, status := range []string{StatusRunning, StatusPending} {
		t.Run(status, func(t *testing.T) {
			ctx := context.Background()
			store, svc, run, root := newWorkflowCommentFixture(t, "unbound-correction-task", "unbound-correction-run", agentGraph("worker"))
			row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
			if err := store.FinishRunflowNode(ctx, row, RunflowNodeFail, nil, time.Now(), WorkflowEventNodeFailed, nil); err != nil {
				t.Fatal(err)
			}
			row, err := store.RunflowNodeByID(ctx, row.ID)
			if err != nil {
				t.Fatal(err)
			}
			row.Input = map[string]any{"project_correction": "approved recovery instruction", "project_correction_gen": fmt.Sprint(row.ExecutionGen + 1)}
			correctionCtx := context.WithValue(context.WithValue(ctx, projectCorrectionFactKey{}, true), projectRepairGateStateKey{}, &projectRepairGateState{})
			row, changed, err := store.createRetryRunflowNodeWithSessionMode(correctionCtx, run, row, RouterSessionModeNew, "")
			if err != nil || !changed || row.SessionKey != "" {
				t.Fatalf("row=%+v changed=%v err=%v", row, changed, err)
			}
			if err := store.BeginRunflowNode(ctx, row, time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.ExecContext(ctx, `UPDATE tasks SET status=? WHERE id=?`, status, run.TaskID); err != nil {
				t.Fatal(err)
			}
			drive := &workflowDrive{done: make(chan struct{})}
			svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): drive}
			if _, err := svc.recoverRunflowsOnStartup(ctx, root.ID, store, nil); err != nil {
				t.Fatal(err)
			}
			fresh, err := store.RunflowNodeByID(ctx, row.ID)
			if err != nil || fresh.Status != RunflowNodePending || fresh.ExecutionGen != row.ExecutionGen+1 || !strings.Contains(withProjectCorrection(fresh, ""), "approved recovery instruction") {
				t.Fatalf("fresh=%+v prompt=%q err=%v", fresh, withProjectCorrection(fresh, ""), err)
			}
			if drive.pending != (status == StatusRunning) {
				t.Fatalf("wake=%v status=%s", drive.pending, status)
			}
		})
	}
}

func TestProjectCorrectionUnboundRecoveryRejectsSessionBindRace(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "unbound-race-task", "unbound-race-run", agentGraph("worker"))
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "previous")
	row.SessionKey = ""
	row.Input = map[string]any{"project_correction": "approved", "project_correction_gen": fmt.Sprint(row.ExecutionGen)}
	input, err := marshalWorkflowJSON(row.Input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE runflow_nodes SET input_json=?,session_key='newly-bound' WHERE id=?`, input, row.ID); err != nil {
		t.Fatal(err)
	}
	changed, err := store.RequeueRunflowNode(ctx, row, "startup_started_without_session")
	if err != nil || changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	fresh, err := store.RunflowNodeByID(ctx, row.ID)
	if err != nil || fresh.SessionKey != "newly-bound" || fresh.Status != RunflowNodeRunning || fresh.ExecutionGen != row.ExecutionGen {
		t.Fatalf("fresh=%+v err=%v", fresh, err)
	}
}
