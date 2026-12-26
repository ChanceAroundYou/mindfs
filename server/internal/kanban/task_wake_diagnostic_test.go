package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLCWakeDiagnostic(t *testing.T) {
	ctx := t.Context()
	svc, root := newTestService(t, &fakeRunner{})
	target := TaskWakeTarget{UserID: "account", SessionKey: "chat"}
	create := func() string {
		d, e := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Wake: target})
		must(t, e, "create")
		return d.Task.ID
	}
	a, b := create(), create()
	store, e := svc.taskStore(root.ID)
	must(t, e, "store")
	read := func(id string) *TaskWakeDiagnostic {
		t.Helper()
		d, e := svc.TaskWakeDiagnostic(ctx, root.ID, id, target)
		must(t, e, "diagnostic")
		if d == nil {
			t.Fatal("missing diagnostic")
		}
		return d
	}
	d := read(a)
	if d.EventType != "unknown" || d.Delivery != "unknown" || d.Processing != "unknown" {
		t.Fatalf("empty: %+v", d)
	}
	for _, other := range []TaskWakeTarget{{UserID: "account", SessionKey: "other"}, {UserID: "other", SessionKey: "chat"}} {
		d, e := svc.TaskWakeDiagnostic(ctx, root.ID, a, other)
		must(t, e, "isolation")
		if d != nil {
			t.Fatalf("leak: %+v", d)
		}
	}
	_, e = store.db.Exec("UPDATE tasks SET last_error='private secret' WHERE id=?", a)
	must(t, e, "error")
	now := time.Now().UTC()
	result := TaskWakeBusy
	var fail error
	var batches []TaskWakeBatch
	sweep := func() {
		t.Helper()
		e := svc.sweepTaskWake(ctx, store, "account", now, func(_ context.Context, b TaskWakeBatch) (TaskWakeResult, error) {
			batches = append(batches, b)
			return result, fail
		})
		if e != nil && !errors.Is(e, fail) {
			t.Fatal(e)
		}
	}
	sweep()
	d = read(a)
	if d.EventType != "task_error" || d.Delivery != "pending" || d.RunID != "" || d.CurrentRun {
		t.Fatalf("busy: %+v", d)
	}
	_, e = store.db.Exec("UPDATE tasks SET last_error='private second' WHERE id=?", b)
	must(t, e, "second")
	result = TaskWakeSubmitted
	fail = errors.New("private secret")
	sweep()
	if len(batches) != 2 || len(batches[1].Events) != 2 {
		t.Fatalf("merge: %+v", batches)
	}
	d = read(a)
	if d.RetryReason != "delivery_unavailable" {
		t.Fatalf("retry: %+v", d)
	}
	now = now.Add(time.Minute)
	result = TaskWakeDelivered
	fail = nil
	sweep()
	d = read(a)
	if d.Delivery != "delivered" || d.DeliveredAt == "" || d.DeliveryRequest == "" || d.Processing != "unknown" {
		t.Fatalf("delivered: %+v", d)
	}
	run := &Runflow{ID: "new-run", TaskID: a, Revision: 1, Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "n", Name: "n", Kind: NodeKindAgent}}}}
	must(t, store.CreateRunflowAndSetEngine(ctx, run), "run")
	d = read(a)
	if d.CurrentRun {
		t.Fatalf("old event claimed current run: %+v", d)
	}
}

func TestLCWakeDiagnosticProject(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	task := lcCutoverTaskID
	st := f.freeze(task, 0)
	f.switchProject(task, st.Generation)
	f.setTaskError(task, "private")
	f.sweepOK()
	request := f.requestFor(task)
	read := func() *TaskWakeDiagnostic {
		t.Helper()
		d, e := f.svc.TaskWakeDiagnostic(f.ctx, f.root, task, TaskWakeTarget{UserID: "account", SessionKey: "chat"})
		must(t, e, "diagnostic")
		if d == nil {
			t.Fatal("missing diagnostic")
		}
		return d
	}
	d := read()
	if d.Delivery != "received" || d.Processing != "unknown" || d.Target != "project_session" {
		t.Fatalf("received: %+v", d)
	}
	f.process(request)
	d = read()
	if d.Processing != "processed" || d.DeliveryTurn == "" {
		t.Fatalf("processed: %+v", d)
	}
}
