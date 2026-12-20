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

func TestRetryAndAnswerKeepLogicalNode(t *testing.T) {
	for _, status := range []string{NodeRunFail, NodeRunWaitingUser} {
		t.Run(status, func(t *testing.T) {
			ctx := context.Background()
			store, _, run, _ := newWorkflowCommentFixture(t, "task-identity", "run-identity", agentGraph("worker"))
			old := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
			if err := store.FinishWorkflowNodeRun(ctx, old, status, map[string]any{"summary": "before"}, time.Now(), WorkflowEventNodeFailed, nil); err != nil {
				t.Fatal(err)
			}
			done := latestAttemptRow(t, store, run.ID, "worker")
			retry := func() (NodeRun, bool, error) {
				if status == NodeRunFail {
					return store.CreateRetryWorkflowNodeRunWithSession(ctx, run, done, "")
				}
				return store.CreateAnsweredWorkflowNodeRunWithSession(ctx, run, done, "a1", "answer", "")
			}
			next, won, err := retry()
			if err != nil || !won {
				t.Fatalf("winner=%v err=%v", won, err)
			}
			rows, err := store.ListWorkflowNodeRuns(ctx, run.ID)
			if err != nil || len(rows) != 1 || next.ID != old.ID || next.ExecutionGen != old.ExecutionGen+1 || next.BindingVersion != old.BindingVersion+1 {
				t.Fatalf("rows=%d gen=%d binding=%d err=%v", len(rows), next.ExecutionGen, next.BindingVersion, err)
			}
			if _, won, _ := retry(); won {
				t.Fatal("stale snapshot claimed twice")
			}
			if ok, err := store.WorkflowNodeHasSession(ctx, run.ID, "worker", "bound"); !ok || err != nil {
				t.Fatalf("lost past session: %v", err)
			}
			if err := store.BeginWorkflowNodeRun(ctx, next, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := store.FinishWorkflowNodeRun(ctx, old, NodeRunSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil); err == nil {
				t.Fatal("old result accepted")
			}
		})
	}
}

func TestRetryRollsBackOnProjectionError(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-rollback", "run-rollback", agentGraph("worker"))
	old := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	if err := store.FinishWorkflowNodeRun(ctx, old, NodeRunFail, nil, time.Now(), WorkflowEventNodeFailed, nil); err != nil {
		t.Fatal(err)
	}
	done := latestAttemptRow(t, store, run.ID, "worker")
	if _, err := store.db.Exec(`CREATE TRIGGER fail_projection BEFORE UPDATE ON workflow_runs BEGIN SELECT RAISE(ABORT,'projection failed'); END`); err != nil {
		t.Fatal(err)
	}
	if _, won, err := store.CreateRetryWorkflowNodeRun(ctx, run, done); err == nil || won {
		t.Fatal("queued despite broken projection")
	}
	if got := latestAttemptRow(t, store, run.ID, "worker"); got.Status != done.Status || got.ExecutionGen != done.ExecutionGen {
		t.Fatal("partial retry")
	}
}

func TestEarlierAnswerReplayCannotResumeLaterQuestion(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-replay", "run-replay", agentGraph("worker"))
	node := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	for i, id := range []string{"first", "second", "first"} {
		if err := store.FinishWorkflowNodeRun(ctx, node, NodeRunWaitingUser, map[string]any{"question": "which?"}, time.Now(), WorkflowEventNodeFailed, nil); err != nil {
			t.Fatal(err)
		}
		waiting := latestAttemptRow(t, store, run.ID, "worker")
		next, won, err := store.CreateAnsweredWorkflowNodeRunWithSession(ctx, run, waiting, "reply", id, "bound")
		if err != nil || won != (i < 2) {
			t.Fatalf("answer %d claimed=%v err=%v", i, won, err)
		}
		if i == 2 {
			if got := latestAttemptRow(t, store, run.ID, "worker"); got.Status != NodeRunWaitingUser || got.ExecutionGen != 2 {
				t.Fatal("replay changed execution")
			}
			return
		}
		if err := store.BeginWorkflowNodeRun(ctx, next, time.Now()); err != nil {
			t.Fatal(err)
		}
		node = next
	}
}

func TestDelayedFailureProjectionAfterRetry(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "task-late", "run-late", agentGraph("worker"))
	old := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	out := map[string]any{"summary": "stale"}
	if err := store.FinishWorkflowNodeRun(ctx, old, NodeRunFail, out, time.Now(), WorkflowEventNodeFailed, nil); err != nil {
		t.Fatal(err)
	}
	done := latestAttemptRow(t, store, run.ID, "worker")
	if _, won, err := store.CreateRetryWorkflowNodeRun(ctx, run, done); err != nil || !won {
		t.Fatal(err)
	}
	_, err := svc.finalizeWorkflowNodeTerminal(ctx, store, run, run.Graph.Nodes[0], done, NodeRunFail, WorkflowEventNodeFailed, out, "late")
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.NodeStates["worker"] != NodeRunPending || fresh.NodeOutputs["worker"] != nil {
		t.Fatalf("old projection won: %v %v", fresh.NodeStates, fresh.NodeOutputs)
	}
}

func TestAnswerReplayRejectsDifferentNode(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-answer-target", "run-answer-target", agentGraph("a", "b"))
	a := startWorkflowAgentNode(t, store, run.ID, "a", "session-a")
	b := startWorkflowAgentNode(t, store, run.ID, "b", "session-b")
	for _, n := range []NodeRun{a, b} {
		if err := store.FinishWorkflowNodeRun(ctx, n, NodeRunWaitingUser, map[string]any{"question": "which?"}, time.Now(), WorkflowEventNodeBlocked, nil); err != nil {
			t.Fatal(err)
		}
	}
	waiting := latestAttemptRow(t, store, run.ID, "a")
	if _, won, err := store.CreateAnsweredWorkflowNodeRunWithSession(ctx, run, waiting, "yes", "answer-a", "session-a"); err != nil || !won {
		t.Fatalf("first answer: %v %v", won, err)
	}
	got, won, err := svc.AnswerWaitingWorkflowNode(ctx, root.ID, run.TaskID, b.ID, "yes", "answer-a")
	if !errors.Is(err, ErrWorkflowNodeAnswerNotActionable) || won || got.ID != "" {
		t.Fatalf("cross-target replay returned %q won=%v err=%v", got.ID, won, err)
	}
}
