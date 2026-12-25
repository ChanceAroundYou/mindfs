package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLCTaskWake(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	create := func(session string) string {
		d, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Wake: TaskWakeTarget{UserID: "account", SessionKey: session}})
		if err != nil {
			t.Fatal(err)
		}
		return d.Task.ID
	}
	set := func(id, status, msg string) {
		if _, err := store.db.Exec("UPDATE tasks SET status=?,last_error=? WHERE id=?", status, msg, id); err != nil {
			t.Fatal(err)
		}
	}
	var calls []TaskWakeBatch
	result := TaskWakeDelivered
	var failure error
	deliver := func(_ context.Context, b TaskWakeBatch) (TaskWakeResult, error) {
		calls = append(calls, b)
		return result, failure
	}
	sweep := func(user string) {
		t.Helper()
		if err := svc.sweepTaskWake(ctx, store, user, now, deliver); err != nil && !errors.Is(err, failure) {
			t.Fatal(err)
		}
	}
	a, b := create("chat"), create("chat")
	set(create(""), StatusSuccess, "")
	set(create("other"), StatusCancelled, "")
	archived := create("other")
	if _, err := store.db.Exec("UPDATE tasks SET status='success',archived_at='archived' WHERE id=?", archived); err != nil {
		t.Fatal(err)
	}
	sweep("account")
	set(a, StatusSuccess, "old error")
	sweep("other")
	if len(calls) != 0 {
		t.Fatalf("spurious delivery: %+v", calls)
	}
	result = TaskWakeBusy
	sweep("account")
	if len(calls) != 1 || len(calls[0].Events) != 1 || calls[0].Events[0].Reason != "success" {
		t.Fatalf("first change: %+v", calls)
	}
	set(b, StatusPending, "failure")
	result = TaskWakeSubmitted
	sweep("account")
	if len(calls) != 2 || len(calls[1].Events) != 2 || calls[1].SessionKey != "chat" || calls[1].RequestID == "" {
		t.Fatalf("merged: %+v", calls)
	}
	// Recover the original batch after submission but before receipt.
	reopened, err := NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	store = reopened
	result = TaskWakeDelivered
	now = now.Add(time.Minute)
	sweep("account")
	sweep("account")
	if len(calls) != 3 || calls[2].RequestID != calls[1].RequestID {
		t.Fatalf("replay: %+v", calls)
	}
	set(b, StatusSuccess, "")
	failure = errors.New("unavailable")
	sweep("account")
	sweep("account")
	if len(calls) != 4 {
		t.Fatalf("retry backoff: %+v", calls)
	}
	now = now.Add(time.Minute)
	failure = nil
	sweep("account")
	sweep("account")
	if len(calls) != 5 || calls[4].RequestID != calls[3].RequestID || calls[4].Events[0].TaskID != b {
		t.Fatalf("retry: %+v", calls)
	}
}

func TestLCTaskWakeRun(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	d, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Wake: TaskWakeTarget{UserID: "acct", SessionKey: "chat"}})
	if err != nil {
		t.Fatal(err)
	}
	store, _ := svc.taskStore(root.ID)
	run := &Runflow{ID: "run-a", TaskID: d.Task.ID, Revision: 1, Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "n", Name: "test", Kind: NodeKindAgent}}}}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertRunflowNode(ctx, RunflowNode{ID: "node", RunID: run.ID, NodeID: "n", Status: RunflowNodeFail}); err != nil {
		t.Fatal(err)
	}
	var events []TaskWakeEvent
	sweep := func() {
		if err := svc.sweepTaskWake(ctx, store, "acct", time.Now().UTC(), func(_ context.Context, b TaskWakeBatch) (TaskWakeResult, error) {
			events = append(events, b.Events...)
			return TaskWakeDelivered, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	sweep()
	sweep()
	if len(events) != 1 || events[0].RunID != "run-a" || events[0].Reason != "run_failed" {
		t.Fatalf("run failure: %+v", events)
	}
	if _, err := svc.Pause(ctx, MoveInput{RootID: root.ID, TaskID: d.Task.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("UPDATE tasks SET last_error='paused' WHERE id=?", d.Task.ID); err != nil {
		t.Fatal(err)
	}
	sweep()
	if len(events) != 1 {
		t.Fatalf("paused: %+v", events)
	}
}

func TestLCTaskWakeStallAndRunChange(t *testing.T) {
	ctx := t.Context()
	svc, root := newTestService(t, nil)
	d, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Wake: TaskWakeTarget{UserID: "acct", SessionKey: "chat"}})
	must(t, err, "create")
	store, err := svc.taskStore(root.ID)
	must(t, err, "store")
	id := d.Task.ID
	run := &Runflow{ID: "run-1", TaskID: id, Revision: 1, Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "node-1", Name: "test", Kind: NodeKindAgent}}}}
	must(t, store.CreateRunflowAndSetEngine(ctx, run), "run")
	must(t, store.UpsertRunflowNode(ctx, RunflowNode{ID: "attempt", SessionKey: "sess-node-1", RunID: run.ID, NodeID: "node-1", Status: RunflowNodeRunning}), "node")
	must(t, store.UpdateTaskStatus(ctx, id, StatusRunning, false), "running")
	now := time.Now().UTC().Add(time.Hour)
	var events []TaskWakeEvent
	result := TaskWakeDelivered
	sweep := func() {
		t.Helper()
		must(t, svc.sweepTaskWake(ctx, store, "acct", now, func(_ context.Context, b TaskWakeBatch) (TaskWakeResult, error) {
			events = append(events, b.Events...)
			return result, nil
		}), "sweep")
	}
	sweep()
	if len(events) != 0 {
		t.Fatal("unknown output became stall")
	}
	svc.NoteSessionTurnOutput(ctx, root.ID, "sess-node-1", now.Add(-11*time.Minute))
	sweep()
	now = now.Add(time.Hour)
	sweep()
	if len(events) != 1 || events[0].Reason != "stalled_turn" {
		t.Fatalf("stall: %+v", events)
	}
	svc.NoteSessionTurnOutput(ctx, root.ID, "sess-node-1", now)
	sweep()
	ask := pendingAskNodeQuestionInput()
	ask.TaskID = id
	ask.RootID = root.ID
	_, err = NewPendingAskStore(store.db).CreatePendingAsk(ctx, ask)
	must(t, err, "ask")
	result = TaskWakeBusy
	sweep()
	if len(events) != 2 || events[1].Reason != "awaiting_user" {
		t.Fatalf("ask: %+v", events)
	}
	// The old ask and old running node survive this binding change.
	_, err = store.db.Exec("UPDATE task_execution_engines SET runflow_id='' WHERE task_id=?", id)
	must(t, err, "unbind old run")
	must(t, store.UpdateTaskStatus(ctx, id, StatusPending, false), "pending")
	result = TaskWakeDelivered
	sweep()
	sweep()
	if len(events) != 2 {
		t.Fatalf("obsolete ask replay: %+v", events)
	}
	must(t, store.UpdateTaskStatus(ctx, id, StatusSuccess, true), "success")
	sweep()
	if len(events) != 3 || events[2].RunID != "" || events[2].Reason != "success" {
		t.Fatalf("final: %+v", events)
	}
}

func TestLCTaskWakeTerminalFence(t *testing.T) {
	ctx := t.Context()
	svc, root := newTestService(t, nil)
	store, err := svc.taskStore(root.ID)
	must(t, err, "open")
	want := map[string]string{}
	for _, move := range []struct {
		apply  func(context.Context, MoveInput) (TaskDetail, error)
		reason string
	}{{svc.Complete, "success"}, {svc.Fail, "task_failed"}, {svc.Cancel, ""}} {
		d, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Wake: TaskWakeTarget{UserID: "acct", SessionKey: "origin"}})
		must(t, err, "create")
		_, err = move.apply(ctx, MoveInput{RootID: root.ID, TaskID: d.Task.ID, Reason: "terminal test"})
		must(t, err, "terminal")
		if move.reason != "" {
			want[d.Task.ID] = move.reason
		}
	}
	for range 2 {
		must(t, svc.sweepTaskWake(ctx, store, "acct", time.Now(), func(_ context.Context, b TaskWakeBatch) (TaskWakeResult, error) {
			for _, e := range b.Events {
				if want[e.TaskID] != e.Reason {
					t.Fatalf("unexpected wake %+v", e)
				}
				delete(want, e.TaskID)
			}
			return TaskWakeDelivered, nil
		}), "sweep")
	}
	if len(want) > 0 {
		t.Fatalf("terminal revocation lost dispatcher's events: %+v", want)
	}
}

func TestLCTaskWakeDirectStall(t *testing.T) {
	ctx := t.Context()
	svc, root := newTestService(t, nil)
	store, err := svc.taskStore(root.ID)
	must(t, err, "store")
	d, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Wake: TaskWakeTarget{UserID: "acct", SessionKey: "chat"}})
	must(t, err, "create")
	_, err = store.db.Exec("UPDATE tasks SET status='running',main_session_key='direct' WHERE id=?", d.Task.ID)
	must(t, err, "running")
	now := time.Now().UTC()
	svc.NoteSessionTurnOutput(ctx, root.ID, "direct", now.Add(-11*time.Minute))
	row := taskWakeRow{TaskWakeEvent: TaskWakeEvent{TaskID: d.Task.ID}}
	_, _, err = svc.taskWakeFact(ctx, store, &row, now)
	must(t, err, "read")
	if row.Reason != "stalled_turn" {
		t.Fatalf("direct stall ignored: %+v", row)
	}
}
