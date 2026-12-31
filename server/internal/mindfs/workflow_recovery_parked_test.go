package mindfs

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestStartupRecoveryPreservesWorkerWait(t *testing.T) {
	for _, outcome := range []WorkflowNodeOutcome{WorkflowNodeBlocked, WorkflowNodeSilent} {
		t.Run(string(outcome), func(t *testing.T) {
			ctx := t.Context()
			svc, root, store, task, run := newRuntimeHarness(t, agentGraph("worker"), "run-wait")
			runner := newRuntimeRunner(-1)
			runner.outcomes = []WorkflowNodeResult{{Outcome: outcome, Reason: "等待依赖就绪"}}
			svc.SetWorkflowNodeRunner(runner)
			must(t, svc.AdvanceRunflow(ctx, store, task.ID), "first turn")
			old := latestAttemptRow(t, store, run.ID, "worker")
			if old.PendingReason != "" || old.Status != RunflowNodePending || old.Output["outcome"] != string(outcome) || old.FinishedAt.IsZero() {
				t.Fatalf("expected a completed worker wait, got %+v", old)
			}
			for range 2 {
				plan, err := svc.RecoverOnStartupForRoot(ctx, root.ID, fakeSessionProbe{found: true, resumable: true})
				must(t, err, "recover")
				waitRuntimeIdle(t, svc, root.ID, task.ID)
				if len(plan.ResumeRunflowNodeIDs) != 0 || len(plan.UnknownTaskIDs) != 0 || plan.NeedsUser || runner.calls() != 1 {
					t.Fatalf("recovery replayed the worker or requested intervention: calls=%d plan=%+v", runner.calls(), plan)
				}
				got := latestAttemptRow(t, store, run.ID, "worker")
				if !reflect.DeepEqual(old, got) {
					t.Fatalf("changed execution evidence: before=%+v after=%+v", old, got)
				}
			}
			if outcome == WorkflowNodeBlocked {
				_, err := svc.requestProjectRepair(ctx, root.ID, task.ID, run.ID, old.ID, "依赖已就绪，继续执行")
				must(t, err, "explicit continuation")
				waitRuntimeIdle(t, svc, root.ID, task.ID)
				next := latestAttemptRow(t, store, run.ID, "worker")
				if runner.calls() != 2 || next.Status != RunflowNodeSuccess || next.ExecutionGen != old.ExecutionGen+1 || next.SessionKey != old.SessionKey {
					t.Fatalf("explicit continuation: calls=%d row=%+v", runner.calls(), next)
				}
			}
		})
	}
}

func TestStartupRequeueCannotOverwriteConcurrentWorkerWait(t *testing.T) {
	ctx := t.Context()
	_, _, store, _, run := newRuntimeHarness(t, agentGraph("worker"), "run-race")
	pending, won, err := store.ClaimRunflowNode(ctx, workflowTopLevelNode(run, run.Graph.Nodes[0]))
	if err != nil || !won {
		t.Fatal(won, err)
	}
	must(t, store.BeginRunflowNode(ctx, pending, time.Now()), "start")
	running := latestAttemptRow(t, store, run.ID, "worker")
	must(t, store.FinishRunflowNode(ctx, running, RunflowNodePending, map[string]any{"outcome": "blocked"}, time.Now(), WorkflowEventNodeBlocked, nil), "finish")
	for _, stale := range []RunflowNode{pending, running} {
		if changed, err := store.RequeueRunflowNode(ctx, stale, "restart"); err != nil || changed {
			t.Fatalf("stale %s scan overwrote worker result: changed=%v err=%v", stale.Status, changed, err)
		}
	}
	if err := store.BeginRunflowNode(ctx, pending, time.Now()); !errors.Is(err, ErrRunflowNodeNotPending) {
		t.Fatalf("stale dispatch overwrote worker result: %v", err)
	}
}

// A legacy row can retain the worker result without timestamps. If the process
// exited between the receipt and projection commits, a sibling wake still must
// not execute this row.
func TestStartupRecoveryLegacyWaitWithoutProjection(t *testing.T) {
	ctx := t.Context()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("worker"), "run-legacy-wait")
	runner := newRuntimeRunner(-1)
	svc.SetWorkflowNodeRunner(runner)
	n := workflowTopLevelNode(run, run.Graph.Nodes[0])
	n.Output = map[string]any{"outcome": "blocked", "reason": "等待依赖"}
	if _, won, err := store.ClaimRunflowNode(ctx, n); err != nil || !won {
		t.Fatal(won, err)
	}
	plan, err := svc.RecoverOnStartupForRoot(ctx, root.ID, nil)
	must(t, err, "recover")
	waitRuntimeIdle(t, svc, root.ID, task.ID)
	must(t, svc.AdvanceRunflow(ctx, store, task.ID), "another wake")
	got := latestAttemptRow(t, store, run.ID, "worker")
	if runner.calls() != 0 || len(plan.ResumeRunflowNodeIDs) != 0 || !reflect.DeepEqual(got.Output, n.Output) {
		t.Fatalf("legacy result replayed: calls=%d row=%+v plan=%+v", runner.calls(), got, plan)
	}
}
