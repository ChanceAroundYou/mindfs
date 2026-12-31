package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRestoredPendingOriginalDriver(t *testing.T) {
	ctx := context.Background()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("loop", "review"), "original")
	runner := newRuntimeRunner(0)
	runner.release = make(chan struct{})
	svc.SetWorkflowNodeRunner(runner)
	must(t, store.UpdateTaskStatus(ctx, task.ID, StatusRunning, false), "running")
	must(t, svc.WakeRunflow(ctx, root.ID, task.ID, "test"), "wake")
	waitRuntimeStarted(t, runner)
	n, err := store.RunflowNodeByKey(ctx, run.ID, "loop", "", 0)
	must(t, err, "running row")
	plan, err := svc.recoverRunflowsOnStartup(ctx, root.ID, store, nil)
	must(t, err, "startup with live driver")
	if len(plan.UnknownTaskIDs)+len(plan.ResumeRunflowNodeIDs) != 0 {
		t.Fatalf("driver interrupted: %+v", plan)
	}
	changed, err := store.MarkRunflowNodeRecoveryPending(ctx, n, "startup_ambiguous_side_effect")
	if err != nil || !changed {
		t.Fatalf("park %v %v", changed, err)
	}
	svc.SetSessionLiveProbe(func(key string) (SessionLiveState, bool) {
		return SessionLiveState{Active: key == n.SessionKey, LastEventAt: time.Now()}, true
	})
	must(t, svc.recheckRecoveredRunflows(ctx, root.ID, time.Now()), "recheck")
	inserted, err := svc.SettleSessionTurn(ctx, root.ID, TurnSettledInput{Owner: &n, SessionKey: n.SessionKey, TurnID: "original-turn", Excerpt: "done", ToolCalls: 3})
	if err != nil || !inserted {
		t.Fatalf("turn_settled=%v err=%v", inserted, err)
	}
	before, err := store.RunflowNodeByID(ctx, n.ID)
	must(t, err, "before callback")
	if before.PendingReason != RunflowNodePendingReasonRecoveryRequired || runner.calls() != 1 {
		t.Fatalf("premature settlement: %+v", before)
	}
	for range 3 {
		must(t, svc.WakeRunflow(ctx, root.ID, task.ID, "duplicate"), "duplicate wake")
	}
	close(runner.release)
	waitRuntimeIdle(t, svc, root.ID, task.ID)
	got, err := store.RunflowNodeByID(ctx, n.ID)
	must(t, err, "result")
	next, err := store.RunflowNodeByKey(ctx, run.ID, "review", "", 0)
	must(t, err, "review")
	head, err := store.GetTask(ctx, task.ID)
	must(t, err, "task")
	if head.Status != StatusPending || next.Status != RunflowNodeSuccess || got.Status != RunflowNodeSuccess || got.ExecutionGen != n.ExecutionGen || runner.calls() != 2 {
		t.Fatalf("original=%s gen=%d->%d calls=%d", got.Status, n.ExecutionGen, got.ExecutionGen, runner.calls())
	}
}

func TestRestoredPendingLegacyRestart(t *testing.T) {
	ctx := context.Background()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("docs"), "legacy")
	runner := newRuntimeRunner(-1)
	svc.SetWorkflowNodeRunner(runner)
	must(t, store.UpdateTaskStatus(ctx, task.ID, StatusRunning, false), "running")
	n := startWorkflowAgentNode(t, store, run.ID, "docs", "legacy-session")
	_, err := store.MarkRunflowNodeRecoveryPending(ctx, n, "startup_ambiguous_side_effect")
	must(t, err, "park")
	n, err = store.RunflowNodeByID(ctx, n.ID)
	must(t, err, "node")
	changed, err := store.RestoreRunflowNode(ctx, n, "worker session still active; auto-restored by recheck")
	if err != nil || !changed {
		t.Fatalf("restore %v %v", changed, err)
	}
	legacy, err := store.RunflowNodeByID(ctx, n.ID)
	must(t, err, "legacy")
	if err := store.BeginRunflowNode(ctx, legacy, time.Now()); !errors.Is(err, ErrRunflowNodeNotPending) {
		t.Fatalf("legacy dispatch: %v", err)
	}
	for range 2 {
		_, err = svc.recoverRunflowsOnStartup(ctx, root.ID, store, nil)
		must(t, err, "startup")
		waitRuntimeIdle(t, svc, root.ID, task.ID)
	}
	got, err := store.RunflowNodeByID(ctx, n.ID)
	must(t, err, "result")
	if got.PendingReason != RunflowNodePendingReasonRecoveryRequired || got.ExecutionGen != n.ExecutionGen+1 || runner.calls() != 0 {
		t.Fatalf("legacy=%s gen=%d calls=%d", got.Status, got.ExecutionGen, runner.calls())
	}
}

func TestRestoredPendingTwoCards(t *testing.T) {
	ctx := context.Background()
	svc, root, store, first, run := newRuntimeHarness(t, agentGraph("loop"), "run-loop")
	second, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Name: "docs"})
	must(t, err, "second card")
	other := &Runflow{ID: "run-docs", TaskID: second.Task.ID, Revision: 1, Graph: agentGraph("docs")}
	must(t, store.CreateRunflowAndSetEngine(ctx, other), "second run")
	runner := newRuntimeRunner(-1)
	svc.SetWorkflowNodeRunner(runner)
	for _, r := range []*Runflow{run, other} {
		must(t, store.UpdateTaskStatus(ctx, r.TaskID, StatusRunning, false), "running")
		node := r.Graph.Nodes[0].ID
		gen := int64(6)
		if r == other {
			gen = 2
		}
		insertRunflowNode(t, svc, store, root, RunflowNode{ID: runflowNodeID(r.ID, node, "", 0), RunID: r.ID, NodeID: node, Status: RunflowNodePending, ExecutionGen: gen, SessionKey: "session-" + node, Output: map[string]any{"reason": legacyAutoRestoreReason}})
	}
	svc.SetSessionLiveProbe(func(string) (SessionLiveState, bool) {
		return SessionLiveState{Active: true, LastEventAt: time.Now()}, true
	})
	errs := make(chan error, 4)
	for range 4 {
		go func() { errs <- svc.recheckRecoveredRunflows(ctx, root.ID, time.Now()) }()
	}
	for range 4 {
		must(t, <-errs, "concurrent recheck")
	}
	for _, r := range []*Runflow{run, other} {
		node := r.Graph.Nodes[0].ID
		n, err := store.RunflowNodeByKey(ctx, r.ID, node, "", 0)
		must(t, err, "row")
		want := int64(2)
		if r.TaskID == first.ID {
			want = 6
		}
		if n.PendingReason != RunflowNodePendingReasonRecoveryRequired || n.ExecutionGen != want || !workflowNodeParked(n.Output) {
			t.Fatalf("unsafe row %+v", n)
		}
		events, err := store.ListRunflowEvents(ctx, r.ID)
		must(t, err, "events")
		count := 0
		for _, e := range events {
			if e.Type == WorkflowEventNodeUnknown && e.RunflowNodeID == n.ID {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("unknown events=%d", count)
		}
	}
	if runner.calls() != 0 {
		t.Fatal("unexpected replay")
	}
}

func TestRestoredPendingResultFences(t *testing.T) {
	for _, which := range []string{"generation", "binding", "session", "cancel", "pause", "question", "duplicate"} {
		t.Run(which, func(t *testing.T) {
			ctx := context.Background()
			svc, root, store, task, run := newRuntimeHarness(t, agentGraph("docs"), "fences")
			must(t, store.UpdateTaskStatus(ctx, task.ID, StatusRunning, false), "running")
			n := startWorkflowAgentNode(t, store, run.ID, "docs", "original")
			_, err := store.MarkRunflowNodeRecoveryPending(ctx, n, "startup_ambiguous_side_effect")
			must(t, err, "park")
			result := WorkflowNodeResult{Outcome: WorkflowNodeDone, SessionKey: n.SessionKey}
			want := RunflowNodePending
			switch which {
			case "generation":
				n.ExecutionGen++
			case "binding":
				n.BindingVersion++
			case "session":
				result.SessionKey = "another"
			case "cancel":
				_, err = store.CancelRunflowNode(ctx, n, "operator")
				must(t, err, "cancel")
				want = RunflowNodeCancelled
			case "pause":
				must(t, store.UpdateTaskStatus(ctx, task.ID, StatusPending, false), "pause")
			case "question":
				result.Outcome = WorkflowNodeBlocked
				result.Output = map[string]any{"question": "Which branch?"}
			case "duplicate":
				want = RunflowNodeSuccess
			}
			_, err = svc.finishOriginalWorkflowResult(ctx, store, run, run.Graph.Nodes[0], n, result)
			if which == "question" || which == "duplicate" {
				must(t, err, "original result")
				_, err = svc.finishOriginalWorkflowResult(ctx, store, run, run.Graph.Nodes[0], n, WorkflowNodeResult{SessionKey: n.SessionKey, Outcome: WorkflowNodeDone})
			}
			if err == nil {
				t.Fatal("stale or duplicate callback accepted")
			}
			must(t, svc.recheckRecoveredRunflows(ctx, root.ID, time.Now()), "recheck")
			got, err := store.RunflowNodeByID(ctx, n.ID)
			must(t, err, "fresh row")
			if got.Status != want {
				t.Fatalf("status=%s want=%s", got.Status, want)
			}
			if which == "question" {
				asks, err := NewPendingAskStore(store.db).ListOpenPendingAsks(ctx, PendingAskFilter{TaskID: task.ID})
				must(t, err, "asks")
				if len(asks) != 1 || got.PendingReason != RunflowNodePendingReasonAwaitingAnswer {
					t.Fatalf("asks=%d row=%+v", len(asks), got)
				}
			}
		})
	}
}

func TestRestoredPendingInterruptedFinish(t *testing.T) {
	ctx := context.Background()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("docs"), "interrupted")
	runner := newRuntimeRunner(-1)
	svc.SetWorkflowNodeRunner(runner)
	must(t, store.UpdateTaskStatus(ctx, task.ID, StatusRunning, false), "running")
	n := startWorkflowAgentNode(t, store, run.ID, "docs", "original")
	_, err := store.db.ExecContext(ctx, `UPDATE runflow_nodes SET output_json='{"startup_interrupted":true,"parked":"recovery_required"}' WHERE id=?`, n.ID)
	must(t, err, "simulate interruption before terminal write")
	_, err = svc.recoverRunflowsOnStartup(ctx, root.ID, store, fakeSessionProbe{found: true, resumable: true})
	must(t, err, "recover")
	waitRuntimeIdle(t, svc, root.ID, task.ID)
	got, err := store.RunflowNodeByID(ctx, n.ID)
	must(t, err, "row")
	if got.PendingReason != RunflowNodePendingReasonRecoveryRequired || runner.calls() != 0 {
		t.Fatalf("row=%+v calls=%d", got, runner.calls())
	}
}

func TestRestoredPendingApproval(t *testing.T) {
	ctx := context.Background()
	graph := agentGraph("work", "gate", "downstream")
	graph.Nodes[1].Kind = NodeKindHumanGate
	svc, root, store, task, run := newRuntimeHarness(t, graph, "gate")
	runner := newRuntimeRunner(0)
	runner.release = make(chan struct{})
	svc.SetWorkflowNodeRunner(runner)
	must(t, store.UpdateTaskStatus(ctx, task.ID, StatusRunning, false), "running")
	must(t, svc.WakeRunflow(ctx, root.ID, task.ID, "start"), "wake")
	waitRuntimeStarted(t, runner)
	n := latestAttemptRow(t, store, run.ID, "work")
	changed, err := store.MarkRunflowNodeRecoveryPending(ctx, n, "startup_ambiguous_side_effect")
	if err != nil || !changed {
		t.Fatalf("park: %v %v", changed, err)
	}
	close(runner.release)
	waitRuntimeIdle(t, svc, root.ID, task.ID)
	must(t, svc.recheckRecoveredRunflows(ctx, root.ID, time.Now()), "recheck")
	gate := latestAttemptRow(t, store, run.ID, "gate")
	if gate.PendingReason != RunflowNodePendingReasonAwaitingApproval || runner.calls() != 1 {
		t.Fatalf("gate=%+v calls=%d", gate, runner.calls())
	}
}
