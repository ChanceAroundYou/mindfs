package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

func retryEventCount(t *testing.T, store *TaskStore, runID string) int {
	t.Helper()
	events, err := store.ListWorkflowRunEvents(context.Background(), runID)
	if err != nil {
		t.Fatalf("ListWorkflowRunEvents: %v", err)
	}
	n := 0
	for _, ev := range events {
		if ev.Type == WorkflowEventNodeRetried {
			n++
		}
	}
	return n
}

func TestCreateRetryWorkflowNodeRunConvergesOnAttemptKey(t *testing.T) {
	ctx := context.Background()
	_, _, store, _, run := newRuntimeHarness(t, agentGraph("build"), "run-retry-converge")
	original := workflowAttemptNodeRun(run, run.Graph.Nodes[0])
	original.Status = NodeRunFail
	if _, won, err := store.ClaimWorkflowNodeRun(ctx, original); err != nil || !won {
		t.Fatalf("claim original: won=%v err=%v", won, err)
	}

	first, created, err := store.CreateRetryWorkflowNodeRun(ctx, run, original)
	if err != nil || !created {
		t.Fatalf("first retry: created=%v err=%v", created, err)
	}
	second, created, err := store.CreateRetryWorkflowNodeRun(ctx, run, original)
	if err != nil {
		t.Fatalf("second retry: %v", err)
	}
	if created {
		t.Fatal("same (node, attempt+1) must converge, not create a parallel attempt")
	}
	if second.ID != first.ID {
		t.Fatalf("converged row = %s, want %s", second.ID, first.ID)
	}
}

func TestRetryRefusesUnknownNodeWhoseSessionIsStillRunning(t *testing.T) {
	ctx := context.Background()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("build"), "run-retry-live")
	runner := newRuntimeRunner(-1)
	svc.SetWorkflowNodeRunner(runner)

	original := workflowAttemptNodeRun(run, run.Graph.Nodes[0])
	original.SessionKey = "sess-still-live"
	if _, won, err := store.ClaimWorkflowNodeRun(ctx, original); err != nil || !won {
		t.Fatalf("claim original: won=%v err=%v", won, err)
	}
	claimed, err := store.WorkflowNodeRunByID(ctx, original.ID)
	if err != nil {
		t.Fatalf("reload original: %v", err)
	}
	if _, err := store.MarkWorkflowNodeRunUnknown(ctx, claimed, "startup_ambiguous_side_effect"); err != nil {
		t.Fatalf("mark unknown: %v", err)
	}

	svc.SetSessionRunningProbe(func(sessionKey string) bool { return sessionKey == "sess-still-live" })
	if _, err := svc.CreateWorkflowNodeAttempt(ctx, root.ID, task.ID, original.ID, "user_retry"); !errors.Is(err, ErrWorkflowNodeRunNotActionable) {
		t.Fatalf("retry of a live unknown node = %v, want ErrWorkflowNodeRunNotActionable", err)
	}
	if _, err := store.WorkflowNodeRunByKey(ctx, run.ID, "build", "", 0, 2); err == nil {
		t.Fatal("retry must not create attempt 2 while the unknown session is still running")
	}

	svc.SetSessionRunningProbe(func(string) bool { return false })
	if _, err := svc.CreateWorkflowNodeAttempt(ctx, root.ID, task.ID, original.ID, "user_retry"); err != nil {
		t.Fatalf("retry after session stopped: %v", err)
	}
	waitRuntimeIdle(t, svc, root.ID, task.ID)
	if _, err := store.WorkflowNodeRunByKey(ctx, run.ID, "build", "", 0, 2); err != nil {
		t.Fatalf("attempt 2 missing after the session stopped: %v", err)
	}
}

func TestRetryConvergedTerminalAttemptIsRefusedWithoutDuplicateLedger(t *testing.T) {
	ctx := context.Background()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("build"), "run-retry-terminal")
	runner := newRuntimeRunner(-1)
	svc.SetWorkflowNodeRunner(runner)

	original := workflowAttemptNodeRun(run, run.Graph.Nodes[0])
	if _, won, err := store.ClaimWorkflowNodeRun(ctx, original); err != nil || !won {
		t.Fatalf("claim original: won=%v err=%v", won, err)
	}
	claimed, err := store.WorkflowNodeRunByID(ctx, original.ID)
	if err != nil {
		t.Fatalf("reload original: %v", err)
	}
	if _, err := store.MarkWorkflowNodeRunUnknown(ctx, claimed, "startup_ambiguous_side_effect"); err != nil {
		t.Fatalf("mark unknown: %v", err)
	}
	claimed = latestAttemptRow(t, store, run.ID, original.NodeID)
	// 旧的一次重试已经跑完（cancelled）：再拿同一个 original 重试会收敛到那行，
	// 既不会再起回合，也不该补一条 node_retried。
	if _, _, err := store.CreateRetryWorkflowNodeRun(ctx, run, claimed); err != nil {
		t.Fatalf("seed attempt 2: %v", err)
	}
	attempt2, err := store.WorkflowNodeRunByKey(ctx, run.ID, "build", "", 0, 2)
	if err != nil {
		t.Fatalf("load attempt 2: %v", err)
	}
	if _, err := store.MarkWorkflowNodeRunUnknown(ctx, attempt2, "seed"); err != nil {
		t.Fatalf("mark attempt 2: %v", err)
	}
	before := retryEventCount(t, store, run.ID)

	if _, err := svc.CreateWorkflowNodeAttempt(ctx, root.ID, task.ID, original.ID, "user_retry"); !errors.Is(err, ErrWorkflowNodeRunNotActionable) {
		t.Fatalf("retry converging on a terminal attempt = %v, want ErrWorkflowNodeRunNotActionable", err)
	}
	if after := retryEventCount(t, store, run.ID); after != before {
		t.Fatalf("node_retried events = %d, want unchanged %d", after, before)
	}
	if _, err := store.WorkflowNodeRunByKey(ctx, run.ID, "build", "", 0, 3); err == nil {
		t.Fatal("converged retry must not create attempt 3")
	}
}

func TestRetryKeepsBoundSessionByDefault(t *testing.T) {
	ctx := context.Background()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("build"), "run-retry-live")
	runner := newRuntimeRunner(-1)
	svc.SetWorkflowNodeRunner(runner)

	original := workflowAttemptNodeRun(run, run.Graph.Nodes[0])
	original.SessionKey = "original-session"
	claimed, won, err := store.ClaimWorkflowNodeRun(ctx, original)
	if err != nil || !won {
		t.Fatalf("claim=%v err=%v", won, err)
	}
	original = claimed
	if err := store.BeginWorkflowNodeRun(ctx, original, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := store.BindWorkflowNodeSession(ctx, original, "original-session"); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishWorkflowNodeRun(ctx, original, NodeRunFail, nil, time.Now().UTC(), WorkflowEventNodeFailed, nil); err != nil {
		t.Fatal(err)
	}
	next, err := svc.createWorkflowNodeAttempt(ctx, root.ID, task.ID, original.ID, "retry", "")
	if err != nil {
		t.Fatal(err)
	}
	if next.SessionKey != original.SessionKey || sessionModeForNodeRun(next) != RouterSessionModeContinue {
		t.Fatalf("retry session=%q mode=%q", next.SessionKey, sessionModeForNodeRun(next))
	}
}
