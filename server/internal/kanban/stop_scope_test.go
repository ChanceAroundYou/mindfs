package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

// lcStopScopeSetup prepares a running workflow task with a live node, a queued
// direct comment, one queued inbox message, and one persistent wait owned by the
// task. It leaves all communication live so terminal actions must revoke it.
func lcStopScopeSetup(t *testing.T, name string) (*TaskStore, *Service, Task, Runflow, RunflowNode, ContinueRequest, string) {
	t.Helper()
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-stop-"+name, "run-stop-"+name, agentGraph("node-1"))
	if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus(running): %v", err)
	}
	node := startWorkflowAgentNode(t, store, run.ID, "node-1", "sess-stop-"+name)
	comment := postTestComment(t, store, run.TaskID, "comment-stop-"+name, "backlog comment", node.ID)

	req := ProjectInboxRequest{
		RequestID: "req-stop-" + name,
		Scope:     ProjectInboxScope{RootID: root.ID, ProjectID: "proj-stop", TaskID: run.TaskID},
		Body:      "backlog inbox message",
		Queue:     &QueuedMessage{TargetKind: MessageTargetRouter},
	}
	if _, _, err := store.ProjectInbox().Receive(ctx, req); err != nil {
		t.Fatalf("Receive inbox: %v", err)
	}
	wait, created, err := store.WaitSet().RegisterWait(ctx, ProjectWaitRegistration{
		WaitID: "wait-stop-" + name, RootID: root.ID, ProjectID: "proj-stop",
		SessionKey: "sess-stop-" + name, TaskID: run.TaskID, OwnerRef: "owner:main",
		Mode:   ProjectWaitModeAny,
		Target: lcWaitSetTarget("after-stop"),
		Conditions: []ProjectWaitConditionSpec{{
			ConditionID: "cond-a", SourceKind: ProjectWaitSourceExternal,
			SourceID: "job-a", Expect: "done",
		}},
	})
	if err != nil || !created || wait.Status != ProjectWaitStatusWaiting {
		t.Fatalf("RegisterWait = %+v created=%v err=%v", wait, created, err)
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	return store, svc, task, *run, node, comment, req.RequestID
}

func lcStopScopeAssertRevoked(t *testing.T, store *TaskStore, rootID, taskID, reqID, waitID, commentID, reason string) {
	t.Helper()
	ctx := context.Background()
	inbox := store.ProjectInbox()
	receipt, err := inbox.GetReceipt(ctx, reqID)
	if err != nil || receipt.State != ProjectInboxRevoked || receipt.RevokedAt.IsZero() {
		t.Fatalf("inbox receipt = %+v err=%v, want revoked with timestamp", receipt, err)
	}
	if _, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: reqID, TurnID: "late-turn",
		Target: ProjectInboxTarget{RootID: rootID, ProjectID: "proj-stop", TaskID: taskID},
	}); !errors.Is(err, ErrProjectInboxRevoked) || transitioned {
		t.Fatalf("late Consume = transitioned=%v err=%v, want ErrProjectInboxRevoked", transitioned, err)
	}
	pending, err := store.MessageQueue().ListPending(ctx, taskID)
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	for _, msg := range pending {
		if msg.State == MessageStateQueued || msg.State == MessageStatePendingPhase {
			t.Fatalf("queued delivery survived terminal revoke: %+v", msg)
		}
	}
	wait, err := store.ProjectWait().GetWait(ctx, waitID)
	if err != nil || wait.Status != ProjectWaitStatusCancelled {
		t.Fatalf("wait after terminal = %+v err=%v, want cancelled", wait, err)
	}
	comment, err := store.ListOpenWorkflowComments(ctx, taskID)
	if err != nil || len(comment) != 0 {
		t.Fatalf("open comments after terminal = %+v err=%v, want none", comment, err)
	}
}

func TestLCStopScope(t *testing.T) {
	t.Run("terminal success revokes inbox wait and delivery", func(t *testing.T) {
		ctx := context.Background()
		store, svc, task, run, _, comment, reqID := lcStopScopeSetup(t, "success")
		if _, err := svc.Complete(ctx, MoveInput{RootID: task.RootID, TaskID: task.ID, Reason: "ship it"}); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		after, err := store.GetTask(ctx, task.ID)
		if err != nil || after.Status != StatusSuccess {
			t.Fatalf("task after Complete = %+v err=%v, want success", after, err)
		}
		lcStopScopeAssertRevoked(t, store, task.RootID, task.ID, reqID, "wait-stop-success", comment.CommentID, "completed")
		_ = run
	})

	t.Run("terminal cancel revokes inbox wait and delivery", func(t *testing.T) {
		ctx := context.Background()
		svc, root := newTestService(t, nil)
		detail, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Name: "stop-cancel"})
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		store, err := svc.taskStore(root.ID)
		if err != nil {
			t.Fatalf("taskStore: %v", err)
		}
		task, err := store.GetTask(ctx, detail.Task.ID)
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if err := store.UpdateTaskStatus(ctx, task.ID, StatusRunning, false); err != nil {
			t.Fatalf("UpdateTaskStatus(running): %v", err)
		}
		req := ProjectInboxRequest{
			RequestID: "req-stop-cancel",
			Scope:     ProjectInboxScope{RootID: root.ID, ProjectID: "proj-stop", TaskID: task.ID},
			Body:      "backlog", Queue: &QueuedMessage{TargetKind: MessageTargetRouter},
		}
		if _, _, err := store.ProjectInbox().Receive(ctx, req); err != nil {
			t.Fatalf("Receive: %v", err)
		}
		if _, _, err := store.WaitSet().RegisterWait(ctx, ProjectWaitRegistration{
			WaitID: "wait-stop-cancel", RootID: root.ID, ProjectID: "proj-stop",
			SessionKey: "sess-stop-cancel", TaskID: task.ID, OwnerRef: "owner:main",
			Mode: ProjectWaitModeAny, Target: lcWaitSetTarget("after-stop"),
			Conditions: []ProjectWaitConditionSpec{{
				ConditionID: "cond-a", SourceKind: ProjectWaitSourceExternal,
				SourceID: "job-a", Expect: "done",
			}},
		}); err != nil {
			t.Fatalf("RegisterWait: %v", err)
		}
		if _, err := svc.Cancel(ctx, MoveInput{RootID: root.ID, TaskID: task.ID, Reason: "operator stop"}); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		after, err := store.GetTask(ctx, task.ID)
		if err != nil || after.Status != StatusCancelled {
			t.Fatalf("task after Cancel = %+v err=%v, want cancelled", after, err)
		}
		lcStopScopeAssertRevoked(t, store, root.ID, task.ID, req.RequestID, "wait-stop-cancel", "", "cancelled")
	})

	t.Run("235 supervisor reopen and backlog cannot revive completed run", func(t *testing.T) {
		ctx := context.Background()
		store, svc, run, root := newWorkflowCommentFixture(t, "task-235", "run-235", agentGraph("node-1"))
		runner := &continuityFakeRunner{}
		svc.SetWorkflowNodeRunner(runner)
		if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusRunning, false); err != nil {
			t.Fatalf("UpdateTaskStatus(running): %v", err)
		}
		node := startWorkflowAgentNode(t, store, run.ID, "node-1", "sess-235")
		postTestComment(t, store, run.TaskID, "comment-235", "old queued message", node.ID)
		if err := store.FinishRunflowNode(ctx, node, RunflowNodeSuccess,
			map[string]any{"summary": "completed 20:43:38"}, time.Date(2026, 12, 23, 20, 43, 38, 0, time.UTC),
			WorkflowEventNodeSucceeded, nil); err != nil {
			t.Fatalf("FinishRunflowNode: %v", err)
		}
		if _, err := svc.Complete(ctx, MoveInput{RootID: root.ID, TaskID: run.TaskID, Reason: "completed 20:43:38"}); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		if _, err := svc.ReopenWorkflowNode(ctx, root.ID, run.TaskID, node.ID, RouterSessionModeContinue, ""); err == nil {
			t.Fatal("supervisor_reopen after terminal returned nil error, want sealed refusal")
		}
		idleCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := svc.WaitRunflowIdle(idleCtx, root.ID, run.TaskID); err != nil {
			t.Fatalf("WaitRunflowIdle: %v", err)
		}
		after, err := store.GetTask(ctx, run.TaskID)
		if err != nil || after.Status != StatusSuccess {
			t.Fatalf("task after supervisor reopen = %+v err=%v, want success", after, err)
		}
		row, err := store.RunflowNodeByID(ctx, node.ID)
		if err != nil || row.Status != RunflowNodeSuccess {
			t.Fatalf("node after supervisor reopen = %+v err=%v, want success", row, err)
		}
		if got := runner.sessions(); len(got) != 0 {
			t.Fatalf("runner executed after terminal reopen: %v", got)
		}
	})
}
