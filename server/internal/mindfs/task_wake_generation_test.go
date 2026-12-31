package mindfs

import (
	"context"
	"testing"
	"time"
)

func TestTaskWakeSameRunNewExecutionGeneration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
		reason string
	}{
		{"review", RunflowNodeSuccess, "review"}, {"failed", RunflowNodeFail, "run_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			svc, root := newTestService(t, &fakeRunner{})
			d, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Wake: TaskWakeTarget{UserID: "acct", SessionKey: "chat"}})
			if err != nil {
				t.Fatal(err)
			}
			store, err := svc.taskStore(root.ID)
			if err != nil {
				t.Fatal(err)
			}
			run := &Runflow{ID: "run-a", TaskID: d.Task.ID, Revision: 1, Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "n", Kind: NodeKindAgent}}}}
			if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
				t.Fatal(err)
			}
			if err := store.UpsertRunflowNode(ctx, RunflowNode{ID: "node", RunID: run.ID, NodeID: "n", Status: tc.status, ExecutionGen: 6}); err != nil {
				t.Fatal(err)
			}
			var events []TaskWakeEvent
			sweep := func() {
				t.Helper()
				if err := svc.sweepTaskWake(ctx, store, "acct", time.Now().UTC(), func(_ context.Context, b TaskWakeBatch) (TaskWakeResult, error) {
					events = append(events, b.Events...)
					return TaskWakeDelivered, nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			sweep()
			sweep()
			if len(events) != 1 || events[0].Reason != tc.reason {
				t.Fatalf("first delivery: %+v", events)
			}
			if _, err := store.db.ExecContext(ctx, "UPDATE runflow_nodes SET execution_gen=7 WHERE id='node'"); err != nil {
				t.Fatal(err)
			}
			sweep()
			sweep()
			if len(events) != 2 || events[1].Reason != tc.reason {
				t.Fatalf("new generation delivery: %+v", events)
			}
		})
	}
}

func TestTaskWakeGenerationLegacyCursorMigration(t *testing.T) {
	ctx := t.Context()
	svc, root := newTestService(t, &fakeRunner{})
	d, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Wake: TaskWakeTarget{UserID: "acct", SessionKey: "chat"}})
	must(t, err, "task")
	store, err := svc.taskStore(root.ID)
	must(t, err, "store")
	run := &Runflow{ID: "run-a", TaskID: d.Task.ID, Revision: 1, Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "n", Kind: NodeKindAgent}}}}
	must(t, store.CreateRunflowAndSetEngine(ctx, run), "run")
	must(t, store.UpsertRunflowNode(ctx, RunflowNode{ID: "node", RunID: run.ID, NodeID: "n", Status: RunflowNodeFail}), "node")
	var events []TaskWakeEvent
	sweep := func() {
		t.Helper()
		must(t, svc.sweepTaskWake(ctx, store, "acct", time.Now().UTC(), func(_ context.Context, b TaskWakeBatch) (TaskWakeResult, error) {
			events = append(events, b.Events...)
			return TaskWakeDelivered, nil
		}), "sweep")
	}
	sweep()
	if len(events) != 1 {
		t.Fatalf("legacy delivery: %+v", events)
	}
	_, err = store.db.ExecContext(ctx, "UPDATE runflow_nodes SET execution_gen=6 WHERE id='node'")
	must(t, err, "old generation")
	sweep()
	sweep()
	if len(events) != 1 {
		t.Fatalf("legacy migration redelivered: %+v", events)
	}
	_, err = store.db.ExecContext(ctx, "UPDATE runflow_nodes SET execution_gen=7 WHERE id='node'")
	must(t, err, "new generation")
	sweep()
	sweep()
	if len(events) != 2 || events[1].Attempt == "" || events[1].Version == "" {
		t.Fatalf("new generation missing identity: %+v", events)
	}
}

func TestTaskWakeLegacyClaimReplaysOriginalPayload(t *testing.T) {
	ctx := t.Context()
	svc, root := newTestService(t, &fakeRunner{})
	d, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Wake: TaskWakeTarget{UserID: "acct", SessionKey: "chat"}})
	must(t, err, "task")
	store, err := svc.taskStore(root.ID)
	must(t, err, "store")
	run := &Runflow{ID: "run-a", TaskID: d.Task.ID, Revision: 1, Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "n", Kind: NodeKindAgent}}}}
	must(t, store.CreateRunflowAndSetEngine(ctx, run), "run")
	must(t, store.UpsertRunflowNode(ctx, RunflowNode{ID: "node", RunID: run.ID, NodeID: "n", Status: RunflowNodeFail}), "node")
	now := time.Now().UTC()
	var batches []TaskWakeBatch
	result := TaskWakeSubmitted
	sweep := func() {
		t.Helper()
		must(t, svc.sweepTaskWake(ctx, store, "acct", now, func(_ context.Context, b TaskWakeBatch) (TaskWakeResult, error) {
			batches = append(batches, b)
			return result, nil
		}), "sweep")
	}
	sweep()
	_, err = store.db.ExecContext(ctx, "UPDATE runflow_nodes SET execution_gen=6 WHERE id='node'")
	must(t, err, "old generation")
	now = now.Add(time.Minute)
	result = TaskWakeDelivered
	sweep()
	if len(batches) != 2 || batches[0].RequestID != batches[1].RequestID || batches[1].Events[0].Attempt != "" || batches[1].Events[0].Version != "" {
		t.Fatalf("legacy replay changed payload: %+v", batches)
	}
}
