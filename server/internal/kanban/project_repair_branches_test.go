package kanban

import (
	"context"
	"testing"
	"time"
)

func TestProjectRepairIndependentBlockedOccupancy(t *testing.T) {
	graph := agentGraph("a", "b", "c")
	graph.Edges = []WorkflowEdge{{From: "a", To: "c"}}
	run := &Runflow{ID: "run", Graph: graph}
	blocked := func(id string) RunflowNode {
		return RunflowNode{ID: id, RunID: run.ID, NodeID: id, Status: RunflowNodePending, SessionKey: id, FinishedAt: time.Now(), Output: map[string]any{"outcome": "blocked", "reason": "dependency"}}
	}
	a, b, c := blocked("a"), blocked("b"), blocked("c")
	if !projectRepairOpenAllowed(run, a, []RunflowNode{a, b}, nil) {
		t.Fatal("independent blocked sibling rejected")
	}
	for name, other := range map[string]RunflowNode{"dependent": c, "running": func() RunflowNode { x := b; x.Status = RunflowNodeRunning; return x }(), "queued": func() RunflowNode { x := b; x.FinishedAt = time.Time{}; return x }(), "question": func() RunflowNode {
		x := b
		x.Output = map[string]any{"outcome": "blocked", "reason": "x", "question": "why"}
		return x
	}(), "loop": func() RunflowNode { x := b; x.LoopPath = "loop"; return x }()} {
		if projectRepairOpenAllowed(run, a, []RunflowNode{a, other}, nil) {
			t.Fatalf("%s allowed", name)
		}
	}
	if projectRepairOpenAllowed(run, a, []RunflowNode{a, b}, func(string) bool { return true }) {
		t.Fatal("active session allowed")
	}
}

func TestProjectRepairIndependentPriorFacts(t *testing.T) {
	ctx := context.Background()
	graph := agentGraph("a", "b")
	graph.Edges = nil
	store, _, run, _ := newWorkflowCommentFixture(t, "branch-task", "branch-run", graph)
	a := startWorkflowAgentNode(t, store, run.ID, "a", "a-session")
	b := startWorkflowAgentNode(t, store, run.ID, "b", "b-session")
	for _, n := range []RunflowNode{a, b} {
		if err := store.FinishRunflowNode(ctx, n, RunflowNodePending, map[string]any{"outcome": "blocked", "reason": "wait"}, time.Now(), WorkflowEventNodeBlocked, nil); err != nil {
			t.Fatal(err)
		}
	}
	a, _ = store.RunflowNodeByID(ctx, a.ID)
	event := RunflowEvent{RunID: run.ID, NodeID: b.NodeID, RunflowNodeID: b.ID, Type: projectCorrectionFactEvent, Payload: map[string]any{"project_repair_fact": "legacy", "action_id": "action-b"}, CreatedAt: time.Now().Add(time.Second)}
	if _, err := store.AppendRunflowEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	check := func(wantPrior, wantEffect int) {
		t.Helper()
		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		p, e, err := projectUnsourcedPriorTx(ctx, tx, run, a, true)
		if err != nil || p != wantPrior || e != wantEffect {
			t.Fatalf("prior=%d effect=%d err=%v", p, e, err)
		}
	}
	check(0, 0)
	if err := store.AddEvent(ctx, TaskEvent{ID: "effect-b", TaskID: run.TaskID, Type: "project_effect", Payload: `{"kind":"request_repair","run_id":"branch-run","action_id":"action-b"}`, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	check(0, 0)
	// A later graph edit cannot turn a new node into an original sibling.
	_, err := store.db.ExecContext(ctx, "UPDATE runflow_nodes SET created_at=? WHERE id=?", time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano), a.ID)
	must(t, err, "make target newer than the correction")
	check(1, 1)
	_, err = store.db.ExecContext(ctx, "UPDATE runflow_nodes SET created_at=? WHERE id=?", time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano), a.ID)
	must(t, err, "restore original sibling")
	if err := store.AddEvent(ctx, TaskEvent{ID: "orphan", TaskID: run.TaskID, Type: "project_effect", Payload: `{"kind":"request_repair","action_id":"orphan"}`, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	check(0, 1)
	event.NodeID = a.NodeID
	event.RunflowNodeID = a.ID
	event.Payload = map[string]any{"project_repair_fact": "legacy", "action_id": "action-a"}
	if _, err := store.AppendRunflowEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	check(1, 1)
	event.NodeID = "renamed-b"
	event.RunflowNodeID = b.ID
	event.Payload = map[string]any{"project_repair_fact": "legacy", "action_id": "renamed"}
	if _, err := store.AppendRunflowEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	check(2, 1)
}

func TestProjectRepairIndependentConcurrentOnlyOne(t *testing.T) {
	ctx := context.Background()
	graph := agentGraph("a", "b")
	graph.Edges = nil
	store, _, run, _ := newWorkflowCommentFixture(t, "concurrent-branch-task", "concurrent-branch-run", graph)
	a := startWorkflowAgentNode(t, store, run.ID, "a", "a-session")
	b := startWorkflowAgentNode(t, store, run.ID, "b", "b-session")
	for _, n := range []RunflowNode{a, b} {
		if err := store.FinishRunflowNode(ctx, n, RunflowNodePending, map[string]any{"outcome": "blocked", "reason": "wait"}, time.Now(), WorkflowEventNodeBlocked, nil); err != nil {
			t.Fatal(err)
		}
	}
	a, _ = store.RunflowNodeByID(ctx, a.ID)
	b, _ = store.RunflowNodeByID(ctx, b.ID)
	start := make(chan struct{})
	results := make(chan bool, 2)
	for _, n := range []RunflowNode{a, b} {
		go func(n RunflowNode) {
			<-start
			guard := context.WithValue(ctx, projectRepairGuardKey{}, true)
			_, won, _ := store.createRetryRunflowNodeWithSessionMode(guard, run, n, RouterSessionModeContinue, n.SessionKey)
			results <- won
		}(n)
	}
	close(start)
	wins := 0
	for i := 0; i < 2; i++ {
		if <-results {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("got %d successful concurrent repairs", wins)
	}
}

func TestProjectRepairIndependentSerialContinuation(t *testing.T) {
	ctx := context.Background()
	graph := agentGraph("a", "b")
	graph.Edges = nil
	store, svc, run, root := newWorkflowCommentFixture(t, "serial-branch-task", "serial-branch-run", graph)
	a := startWorkflowAgentNode(t, store, run.ID, "a", "a-session")
	b := startWorkflowAgentNode(t, store, run.ID, "b", "b-session")
	for _, n := range []RunflowNode{a, b} {
		if err := store.FinishRunflowNode(ctx, n, RunflowNodePending, map[string]any{"outcome": "blocked", "reason": "wait"}, time.Now(), WorkflowEventNodeBlocked, nil); err != nil {
			t.Fatal(err)
		}
	}
	svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): {done: make(chan struct{})}}
	next, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, a.ID, "continue a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.preflightProjectRepair(ctx, root.ID, run.TaskID, run.ID, b.ID, "continue b"); err == nil {
		t.Fatal("queued branch must block concurrent continuation")
	}
	if err = store.BeginRunflowNode(ctx, next, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = store.FinishRunflowNode(ctx, next, RunflowNodeSuccess, map[string]any{"result": "done"}, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	if err = store.UpdateTaskStatus(ctx, run.TaskID, StatusPending, false); err != nil {
		t.Fatal(err)
	}
	second, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, b.ID, "continue b")
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != b.ID || second.ExecutionGen != b.ExecutionGen+1 {
		t.Fatalf("wrong continuation: %+v", second)
	}
}
