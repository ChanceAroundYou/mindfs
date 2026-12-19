package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestReopenKeepsQueueButRejectsOldExecution(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "task-reopen", "run-reopen", agentGraph("worker"))
	old := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	act, err := store.AppendTaskActivity(ctx, TaskActivity{ID: "before-reopen", TaskID: run.TaskID, Type: ActivityTypeSystemEvent, Author: "router", Role: "system", Status: ActivityStatusCompleted, Body: "continue"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeliverActivityToNodeRun(ctx, run.TaskID, act.ID, old.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishWorkflowNodeRun(ctx, old, NodeRunSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	done := latestAttemptRow(t, store, run.ID, "worker")
	next, won, err := store.CreateRetryWorkflowNodeRunWithSession(ctx, run, done, "bound")
	if err != nil || !won {
		t.Fatalf("reopen %v %v", won, err)
	}
	target := MessageTarget{TaskID: run.TaskID, Kind: MessageTargetNode, RunflowID: run.ID, NodeID: old.NodeID, SessionKey: next.SessionKey, BindingVersion: next.BindingVersion}
	msg, err := store.MessageQueue().NextPending(ctx, target)
	if err != nil || msg == nil || msg.Body != "continue" || next.BindingVersion != old.BindingVersion {
		t.Errorf("pending message=%v err=%v binding %d -> %d", msg, err, old.BindingVersion, next.BindingVersion)
	}
	if err := store.BeginWorkflowNodeRun(ctx, old, time.Now()); !errors.Is(err, ErrWorkflowNodeRunNotQueued) {
		t.Fatalf("stale execution started: %v", err)
	}
	if err := store.BeginWorkflowNodeRun(ctx, next, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendWorkflowRunEvent(ctx, WorkflowRunEvent{RunID: run.ID, NodeID: old.NodeID, NodeRunID: old.ID, Type: WorkflowEventNodeAgentDone, Payload: map[string]any{"output": map[string]any{"summary": "old"}}}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := svc.workflowNodeAgentDoneOutput(ctx, store, next); found || err != nil {
		t.Errorf("recovered stale output: %t %v", found, err)
	}
	if _, err := store.AppendWorkflowRunEvent(ctx, WorkflowRunEvent{RunID: run.ID, NodeID: next.NodeID, NodeRunID: next.ID, Type: WorkflowEventNodeAgentDone, Payload: map[string]any{"execution_gen": next.ExecutionGen, "output": map[string]any{"summary": "new"}}}); err != nil {
		t.Fatal(err)
	}
	if out, found, err := svc.workflowNodeAgentDoneOutput(ctx, store, next); !found || err != nil || out["summary"] != "new" {
		t.Errorf("current output: %v %t %v", out, found, err)
	}
	if ok, err := store.MarkWorkflowNodeRunUnknown(ctx, old, "late"); ok || err != nil {
		t.Fatalf("late interrupt %v %v", ok, err)
	}
	if err := store.FinishWorkflowNodeRun(ctx, old, NodeRunFail, nil, time.Now(), WorkflowEventNodeFailed, nil); err == nil {
		t.Fatal("late finish accepted")
	}
	if err := store.FinishWorkflowNodeRun(ctx, next, NodeRunSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	if _, won, err := store.CreateRetryWorkflowNodeRunWithSession(ctx, run, done, "bound"); won || !errors.Is(err, ErrWorkflowNodeRunNotActionable) {
		t.Fatalf("replayed reopen %v %v", won, err)
	}
}

func TestRequeueInvalidatesOldExecution(t *testing.T) {
	for _, restore := range []bool{true, false} {
		t.Run(map[bool]string{true: "restore", false: "restart"}[restore], func(t *testing.T) {
			ctx := context.Background()
			store, _, run, _ := newWorkflowCommentFixture(t, "task", "run", agentGraph("worker"))
			old := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
			if restore {
				if ok, err := store.CancelWorkflowNodeRun(ctx, old, "stop"); !ok || err != nil {
					t.Fatal(ok, err)
				}
				if ok, err := store.RestoreWorkflowNodeRun(ctx, latestAttemptRow(t, store, run.ID, "worker"), "restore"); !ok || err != nil {
					t.Fatal(ok, err)
				}
			} else if ok, err := store.RequeueWorkflowNodeRun(ctx, old, "restart"); !ok || err != nil {
				t.Fatal(ok, err)
			}
			next := latestAttemptRow(t, store, run.ID, "worker")
			if err := store.BeginWorkflowNodeRun(ctx, next, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := store.FinishWorkflowNodeRun(ctx, old, NodeRunFail, nil, time.Now(), WorkflowEventNodeFailed, nil); err == nil {
				t.Fatal("late result overwrote resumed node")
			}
			if next.BindingVersion != old.BindingVersion || next.SessionKey != old.SessionKey || next.ExecutionGen <= old.ExecutionGen {
				t.Fatal("unexpected execution identity")
			}
		})
	}
}
