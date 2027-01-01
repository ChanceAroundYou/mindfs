package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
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

func TestProjectBatchWriteReceiptsAcrossTurns(t *testing.T) {
	f := newLCCloseout(t)
	f.approve(t, f.request(t, "record_acceptance", lcEvidence("result.txt"), true))
	source := &ownerTurnSource{legacyOwnerSource: legacyOwnerSource{allowed: true}, grant: ProjectDialogReadGrant{
		WorkspaceOwner: true, ActorID: ProjectMainContextKey, ProjectID: f.ref.ProjectID, RootID: f.rootID, RootInstance: f.ref.RootInstance, Revision: f.ref.Revision, RootPath: f.store.root.RootPath, Capability: lcVerifiedReadCap()}}
	f.svc.SetProjectDialogReadGrantSource(source)
	type result struct {
		Items []struct {
			State  string `json:"state"`
			Result struct {
				State      string `json:"state"`
				ApprovalID string `json:"approval_id"`
				ActionID   string `json:"action_id"`
				RunID      string `json:"run_id"`
			} `json:"result"`
		} `json:"items"`
	}
	complete := projectBatchWrite{RequestID: "complete-1", Task: f.tasks["task-a"], Op: "complete_task", RunID: f.runID, Summary: "verified"}
	archive := projectBatchWrite{RequestID: "archive-1", Task: f.tasks["task-a"], Op: "archive_task", RunID: f.runID}
	invoke := func(client string, items []projectBatchWrite) result {
		var got result
		f.next = func(ctx context.Context, req RouterAgentRequest) error {
			for _, tool := range req.Tools {
				if tool.Name == "project_manage" {
					raw, _ := json.Marshal(projectCloseoutArgs{Management: &projectManagement{Op: "batch_write", Writes: items}})
					reply, err := tool.Handler(ctx, raw)
					if err != nil {
						return err
					}
					return json.Unmarshal([]byte(reply), &got)
				}
			}
			return errors.New("no management tool")
		}
		f.postAndServe(t, client, "处理任务")
		return got
	}
	first := invoke("batch-first", []projectBatchWrite{archive, {RequestID: "no-access", Task: f.tasks["task-b"], Op: "archive_task", RunID: f.runID}, complete})
	if len(first.Items) != 3 || first.Items[0].Result.State != "failed" || first.Items[1].State != "denied" || first.Items[2].Result.State != "processed" {
		t.Fatalf("first: %+v", first)
	}
	second := invoke("batch-second", []projectBatchWrite{complete, archive})
	if second.Items[0].Result.State != "processed" || second.Items[1].Result.State != "failed" || second.Items[0].Result.ActionID != first.Items[2].Result.ActionID {
		t.Fatalf("replay: %+v", second)
	}
	// Simulate interruption after the durable claim and before settlement. The
	// task is now archivable, but the original unknown request must not run.
	unknownID := "batch-write:" + projectPayloadHash(f.ref.ProjectID+"\x00"+f.ref.RootInstance+"\x00"+archive.RequestID)
	_, err := f.store.db.Exec(`UPDATE project_target_receipts SET receipt_json=? WHERE request_id=?`, `{"state":"execution_unknown","started":false}`, unknownID)
	must(t, err, "simulate interrupted claim")
	unknown := invoke("batch-unknown", []projectBatchWrite{archive})
	if unknown.Items[0].Result.State != "execution_unknown" {
		t.Fatalf("unknown replay: %+v", unknown)
	}
	var archiveAsks int
	must(t, f.store.db.QueryRow("SELECT count(*) FROM pending_asks WHERE task_id=? AND action_kind='project.archive_task'", complete.Task).Scan(&archiveAsks), "count unknown archive")
	if archiveAsks != 0 {
		t.Fatalf("unknown request replayed: %d", archiveAsks)
	}
	changed := complete
	changed.Summary = "different"
	conflict := invoke("batch-conflict", []projectBatchWrite{changed})
	if conflict.Items[0].State != "conflict" {
		t.Fatalf("conflict: %+v", conflict)
	}
	archive.RequestID = "archive-2"
	third := invoke("batch-archive", []projectBatchWrite{complete, archive})
	if third.Items[0].Result.State != "processed" || third.Items[1].Result.State != "processed" {
		t.Fatalf("archive retry: %+v", third)
	}
	fourth := invoke("batch-archived", []projectBatchWrite{complete, archive})
	if fourth.Items[0].Result.State != "processed" || fourth.Items[1].Result.State != "processed" {
		t.Fatalf("archived replay: %+v", fourth)
	}
	for _, item := range []string{first.Items[2].Result.RunID, second.Items[0].Result.RunID, third.Items[1].Result.RunID, fourth.Items[0].Result.RunID, fourth.Items[1].Result.RunID} {
		if item != f.runID {
			t.Fatalf("lost original run %q: first=%+v second=%+v third=%+v fourth=%+v", f.runID, first, second, third, fourth)
		}
	}
	var n int
	must(t, f.store.db.QueryRow("SELECT count(*) FROM pending_asks WHERE task_id=? AND action_kind='project.complete_task'", complete.Task).Scan(&n), "count completion")
	if n != 1 {
		t.Fatalf("completion repeated: %d", n)
	}
}

func TestProjectBatchCompleteThenArchiveSameTurn(t *testing.T) {
	f := newLCCloseout(t)
	f.approve(t, f.request(t, "record_acceptance", lcEvidence("result.txt"), true))
	f.svc.SetProjectDialogReadGrantSource(&ownerTurnSource{legacyOwnerSource: legacyOwnerSource{allowed: true}, grant: ProjectDialogReadGrant{WorkspaceOwner: true, ActorID: ProjectMainContextKey, ProjectID: f.ref.ProjectID, RootID: f.rootID, RootInstance: f.ref.RootInstance, Revision: f.ref.Revision, RootPath: f.store.root.RootPath, Capability: lcVerifiedReadCap()}})
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name == "project_manage" {
				items := []projectBatchWrite{{RequestID: "invalid", Task: f.tasks["task-a"], Op: "complete_task"}, {RequestID: "wrong-run", Task: f.tasks["task-a"], Op: "complete_task", RunID: "old", Summary: "verified"}, {RequestID: "complete", Task: f.tasks["task-a"], Op: "complete_task", RunID: f.runID, Summary: "verified"}, {RequestID: "archive", Task: f.tasks["task-a"], Op: "archive_task", RunID: f.runID}}
				raw, _ := json.Marshal(projectCloseoutArgs{Management: &projectManagement{Op: "batch_write", Writes: items}})
				reply, err := tool.Handler(ctx, raw)
				if err != nil {
					return err
				}
				var got struct {
					Items []struct {
						State  string `json:"state"`
						Result struct {
							State string `json:"state"`
						} `json:"result"`
					} `json:"items"`
				}
				if err := json.Unmarshal([]byte(reply), &got); err != nil {
					return err
				}
				if len(got.Items) != 4 || got.Items[0].State != "invalid" || got.Items[1].Result.State != "failed" || got.Items[2].Result.State != "processed" || got.Items[3].Result.State != "processed" {
					return fmt.Errorf("same turn: %s", reply)
				}
				return nil
			}
		}
		return errors.New("no management tool")
	}
	f.postAndServe(t, "batch-complete-archive", "完成并归档")
	task, err := f.store.GetTask(t.Context(), f.tasks["task-a"])
	must(t, err, "task")
	if task.Status != StatusSuccess || task.ArchivedAt == "" {
		t.Fatalf("not archived: %+v", task)
	}
}

func TestProjectBatchBlocksArchiveAfterUnknownCompletion(t *testing.T) {
	f := newLCCloseout(t)
	f.svc.SetProjectDialogReadGrantSource(&ownerTurnSource{legacyOwnerSource: legacyOwnerSource{allowed: true}, grant: ProjectDialogReadGrant{WorkspaceOwner: true, ActorID: ProjectMainContextKey, ProjectID: f.ref.ProjectID, RootID: f.rootID, RootInstance: f.ref.RootInstance, Revision: f.ref.Revision, RootPath: f.store.root.RootPath, Capability: lcVerifiedReadCap()}})
	task, err := f.store.GetTask(t.Context(), f.tasks["task-a"])
	must(t, err, "task")
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name == "project_manage" {
				complete := projectBatchWrite{RequestID: "unknown-complete", Task: "  " + task.ID + "  ", Op: "complete_task", RunID: "wrong-run", Summary: "verified"}
				call := func(items []projectBatchWrite) (string, error) {
					raw, _ := json.Marshal(projectCloseoutArgs{Management: &projectManagement{Op: "batch_write", Writes: items}})
					return tool.Handler(ctx, raw)
				}
				if _, err := call([]projectBatchWrite{complete}); err != nil {
					return err
				}
				id := "batch-write:" + projectPayloadHash(f.ref.ProjectID+"\x00"+f.ref.RootInstance+"\x00"+complete.RequestID)
				if _, err := f.store.db.ExecContext(ctx, `UPDATE project_target_receipts SET receipt_json=? WHERE request_id=?`, `{"state":"execution_unknown","started":false}`, id); err != nil {
					return err
				}
				archive := projectBatchWrite{RequestID: "archive-blocked", Task: fmt.Sprintf("#%d", task.TaskNumber), Op: "archive_task", RunID: f.runID}
				for _, state := range []string{"execution_unknown", "approval_requested"} {
					if _, err := f.store.db.ExecContext(ctx, `UPDATE project_target_receipts SET receipt_json=? WHERE request_id=?`, `{"state":"`+state+`","started":false}`, id); err != nil {
						return err
					}
					replacement := complete
					replacement.RequestID = "replacement-" + state
					replacement.Task = task.ID
					replacement.RunID = f.runID
					invalid := complete
					invalid.Summary = ""
					reply, err := call([]projectBatchWrite{complete, invalid, replacement, archive, complete})
					if err != nil {
						return err
					}
					var got struct {
						Items []struct {
							State  string `json:"state"`
							Result struct {
								State string `json:"state"`
							} `json:"result"`
						} `json:"items"`
					}
					if json.Unmarshal([]byte(reply), &got) != nil || len(got.Items) != 5 || got.Items[0].Result.State != state || got.Items[1].State != "invalid" || got.Items[2].State != "blocked" || got.Items[3].State != "blocked" || got.Items[4].Result.State != state {
						return fmt.Errorf("unresolved replacement: %s", reply)
					}
				}
				if _, err := f.store.db.ExecContext(ctx, `UPDATE project_target_receipts SET receipt_json=? WHERE request_id=?`, `{"state":"execution_unknown","started":false}`, id); err != nil {
					return err
				}
				for _, change := range []string{"none", "summary", "selector"} {
					current := complete
					if change == "summary" {
						current.Summary = "different"
					} else if change == "selector" {
						current.Task = task.ID
					}
					reply, err := call([]projectBatchWrite{current, archive})
					if err != nil {
						return err
					}
					var got struct {
						Items []struct {
							State  string `json:"state"`
							Result struct {
								State string `json:"state"`
							} `json:"result"`
						} `json:"items"`
					}
					if err := json.Unmarshal([]byte(reply), &got); err != nil {
						return err
					}
					if len(got.Items) != 2 || got.Items[1].State != "blocked" || (change == "none" && got.Items[0].Result.State != "execution_unknown") || (change != "none" && got.Items[0].State != "conflict") {
						return fmt.Errorf("unresolved completion: %s", reply)
					}
				}
				if _, err := f.store.db.ExecContext(ctx, `UPDATE project_target_receipts SET receipt_json=? WHERE request_id=?`, `{"state":"approval_requested","started":false}`, id); err != nil {
					return err
				}
				pending, err := call([]projectBatchWrite{complete, archive})
				if err != nil {
					return err
				}
				var pendingRows struct {
					Items []struct {
						State string `json:"state"`
					} `json:"items"`
				}
				if json.Unmarshal([]byte(pending), &pendingRows) != nil || len(pendingRows.Items) != 2 || pendingRows.Items[1].State != "blocked" {
					return fmt.Errorf("pending completion: %s", pending)
				}
				var n int
				if err := f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM project_target_receipts WHERE payload_json LIKE '%archive-blocked%'`).Scan(&n); err != nil {
					return err
				}
				if n != 0 {
					return fmt.Errorf("blocked archive claimed: %d", n)
				}
				return nil
			}
		}
		return errors.New("no management tool")
	}
	f.postAndServe(t, "batch-blocked", "核对完成后归档")
}

func TestProjectBatchFailureDoesNotBlockOtherTask(t *testing.T) {
	f := newLCCloseout(t)
	f.switchTaskToProject(t, "task-b")
	must(t, f.svc.SetProjectDialogActionPilot(nil), "clear injected pilot")
	for _, label := range []string{"task-a", "task-b"} {
		_, err := f.svc.ProjectPilotRegister(t.Context(), f.rootID, f.tasks[label], 2, f.svc.ApprovalUser(), time.Hour)
		must(t, err, "register pilot")
	}
	graph := wfDef(wfNode("build", NodeKindAgent))
	graph.Completion = nodeDoneContract()
	must(t, f.store.CreateRunflowAndSetEngine(t.Context(), &Runflow{ID: "run-batch-b", TaskID: f.tasks["task-b"], Revision: 1, Graph: graph}), "run b")
	_, err := f.store.db.Exec(`UPDATE tasks SET status=? WHERE id=?`, StatusSuccess, f.tasks["task-b"])
	must(t, err, "terminal b")
	f.svc.SetProjectDialogReadGrantSource(&ownerTurnSource{legacyOwnerSource: legacyOwnerSource{allowed: true}, grant: ProjectDialogReadGrant{WorkspaceOwner: true, ActorID: ProjectMainContextKey, ProjectID: f.ref.ProjectID, RootID: f.rootID, RootInstance: f.ref.RootInstance, Revision: f.ref.Revision, RootPath: f.store.root.RootPath, Capability: lcVerifiedReadCap()}})
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name == "project_manage" {
				items := []projectBatchWrite{{RequestID: "bad-a", Task: f.tasks["task-a"], Op: "complete_task", RunID: "wrong", Summary: "done"}, {RequestID: "archive-b", Task: f.tasks["task-b"], Op: "archive_task", RunID: "run-batch-b"}}
				raw, _ := json.Marshal(projectCloseoutArgs{Management: &projectManagement{Op: "batch_write", Writes: items}})
				reply, err := tool.Handler(ctx, raw)
				if err != nil {
					return err
				}
				var got struct {
					Items []struct {
						Result struct {
							State string `json:"state"`
						} `json:"result"`
					} `json:"items"`
				}
				if err := json.Unmarshal([]byte(reply), &got); err != nil {
					return err
				}
				if len(got.Items) != 2 || got.Items[0].Result.State != "failed" || got.Items[1].Result.State != "processed" {
					return fmt.Errorf("two tasks: %s", reply)
				}
				return nil
			}
		}
		return errors.New("no management tool")
	}
	f.postAndServe(t, "batch-two-tasks", "处理两张任务")
}
