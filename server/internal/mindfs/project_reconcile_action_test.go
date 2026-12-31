package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestProjectControlRecoverByOriginalReceipt(t *testing.T) {
	for _, op := range []string{"send", "interrupt", "resume", "reconcile", "timeout", "bad_binding"} {
		t.Run(op, func(t *testing.T) {
			f := newLCCloseout(t)
			ctx := t.Context()
			status, operation := "running", op
			switch op {
			case "resume":
				status = "fail"
				f.svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(f.rootID, f.tasks["task-a"]): {done: make(chan struct{})}}
			case "reconcile":
				status = "success"
			case "timeout", "bad_binding":
				operation = "interrupt"
			}
			_, err := f.store.db.Exec("UPDATE runflow_nodes SET status=?,session_key='session-A' WHERE id='node-closeout'", status)
			must(t, err, "target")
			c := &lcRaceCanceller{onCancel: func(context.Context, RunflowNode) error {
				if op == "timeout" {
					return context.DeadlineExceeded
				}
				return nil
			}}
			f.svc.WorkflowNodeCancellerPort = c
			a := claimResume(t, f.life, f.controlCard(t, operation))
			result, err := f.svc.ResumeApprovedProjectAction(ctx, a)
			if op == "timeout" {
				if !errors.Is(err, ErrProjectActionSubmitUnknown) {
					t.Fatalf("timeout: %v", err)
				}
			} else {
				must(t, err, "apply")
				_, err = f.store.db.Exec("UPDATE project_task_cutover_claims SET state='unknown',evidence_json='',run_id='' WHERE effect_id=?", result.ActionID)
				must(t, err, "lose settlement")
				if op == "bad_binding" {
					_, err = f.store.db.Exec("UPDATE project_task_cutover_claims SET binding_hash='other' WHERE effect_id=?", result.ActionID)
					must(t, err, "change binding")
				}
			}
			_, err = f.life.MarkInterruptedTaskApprovalExecutionsUnknown(ctx, "interrupted")
			must(t, err, "interrupt")
			old, err := f.life.GetTaskApproval(ctx, a.ID)
			must(t, err, "read")
			err = f.svc.ReconcileInterruptedProjectCloseout(ctx, old, a.UserID)
			after, readErr := f.life.GetTaskApproval(ctx, a.ID)
			must(t, readErr, "result")
			if op == "bad_binding" || op == "timeout" {
				if !errors.Is(err, ErrProjectActionSubmitUnknown) || after.Status != PendingAskStatusExecutionUnknown {
					t.Fatalf("false recovery: %s %v", after.Status, err)
				}
			} else if err != nil || after.Status != PendingAskStatusExecuted {
				t.Fatalf("lost effect: %s %v", after.Status, err)
			}
			if operation == "interrupt" && c.count() != 1 {
				t.Fatal("repeated interrupt")
			}
			if operation == "resume" {
				node, err := f.store.RunflowNodeByID(ctx, "node-closeout")
				must(t, err, "read node")
				if node.ExecutionGen != 1 {
					t.Fatalf("repeated resume: %d", node.ExecutionGen)
				}
			}
			if operation == "send" {
				var queued int
				must(t, f.store.db.QueryRow("SELECT count(*) FROM message_queue WHERE task_id=?", a.TaskID).Scan(&queued), "count")
				if queued != 1 {
					t.Fatalf("repeated send: %d", queued)
				}
			}
		})
	}
}

func TestProjectManageReconcileAction(t *testing.T) {
	f, a, c := orphanedNodeControl(t)
	source := &ownerTurnSource{legacyOwnerSource: legacyOwnerSource{allowed: true}, grant: ProjectDialogReadGrant{
		WorkspaceOwner: true, ActorID: ProjectMainContextKey, ProjectID: f.ref.ProjectID, RootID: f.rootID, RootInstance: f.ref.RootInstance, Revision: f.ref.Revision, RootPath: f.store.root.RootPath, Capability: lcVerifiedReadCap()}}
	f.svc.SetProjectDialogReadGrantSource(source)
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name != "project_manage" {
				continue
			}
			management := map[string]any{"op": "reconcile_action", "approval_id": a.ID}
			call := func() (string, error) {
				raw, _ := json.Marshal(map[string]any{"task_id": a.TaskID, "management": management})
				return tool.Handler(ctx, raw)
			}
			management["approval_id"] = a.ActionPayload["action_id"]
			if _, err := call(); err == nil {
				return errors.New("action ID accepted instead of approval ID")
			}
			management["approval_id"] = a.ID
			management["check"] = "go-test"
			if _, err := call(); err == nil {
				return errors.New("mixed operation accepted")
			}
			delete(management, "check")
			batch, _ := json.Marshal(map[string]any{"management": projectManagement{Op: "reconcile_actions", Actions: []projectReconcileItem{{a.TaskID, a.ID}, {a.TaskID, "unknown"}, {a.TaskID, a.ID}}}})
			for range 2 {
				raw, err := tool.Handler(ctx, batch)
				var receipt struct {
					Items []struct {
						State  string
						Result struct{ Status string }
					}
				}
				if err != nil || json.Unmarshal([]byte(raw), &receipt) != nil || len(receipt.Items) != 3 || receipt.Items[0].Result.Status != "execution_unknown" || receipt.Items[1].State != "denied" || receipt.Items[2].State != "duplicate" {
					return fmt.Errorf("batch %s %v", raw, err)
				}
			}
			for _, status := range []PendingAskStatus{PendingAskStatusExecutionUnknown, PendingAskStatusExecuted, PendingAskStatusExecuted} {
				reply, err := call()
				if err != nil {
					return err
				}
				var got struct {
					Status             PendingAskStatus
					Processed, Started bool
				}
				if json.Unmarshal([]byte(reply), &got) != nil || got.Status != status || got.Processed != (status == PendingAskStatusExecuted) || got.Started {
					return fmt.Errorf("unexpected reconciliation %s want %s", reply, status)
				}
				if status == PendingAskStatusExecutionUnknown {
					_, err = f.store.db.Exec("UPDATE project_interrupt_actions SET state='delivered',result_message='interrupted' WHERE task_id=?", a.TaskID)
					if err != nil {
						return err
					}
				}
			}
			return nil
		}
		return errors.New("no management tool")
	}
	f.postAndServe(t, "recover-action", "核对原动作")
	var n int
	must(t, f.store.db.QueryRow("SELECT COUNT(*) FROM pending_asks WHERE task_id=?", a.TaskID).Scan(&n), "asks")
	if n != 1 || c.count() != 1 {
		t.Fatalf("new approvals or dispatch: %d %d", n, c.count())
	}
}

func TestWorkflowDriverDoesNotInheritProjectWrite(t *testing.T) {
	ctx := context.WithValue(t.Context(), projectEffectKey{}, projectEffect{kind: "control_node"})
	ctx = context.WithValue(ctx, projectCorrectionFactKey{}, true)
	ctx = context.WithValue(ctx, projectTransitionRunKey{}, "previous")
	drive := workflowWakeContext(ctx)
	if drive.Value(projectEffectKey{}) != nil || drive.Value(projectCorrectionFactKey{}) != nil || drive.Value(projectTransitionRunKey{}) != nil {
		t.Fatal("background driver inherited the previous execution's authorization")
	}
	if ctx.Value(projectEffectKey{}) == nil {
		t.Fatal("original receipt lost")
	}
}
