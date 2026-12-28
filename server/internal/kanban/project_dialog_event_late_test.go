package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestProjectTaskEventTerminalProjection(t *testing.T) {
	ctx := context.Background()
	f := newLCTaskEventFixture(t, "project-late")
	binding := f.ensureBinding(t, f.ref)
	store := f.store(t)
	for _, task := range []Task{{ID: "done", Status: StatusSuccess}, {ID: "cancelled", Status: StatusCancelled}, {ID: "pending", Status: StatusPending}} {
		task.RootID = f.root
		if _, err := store.CreateTask(ctx, task, TaskEvent{ID: "create-" + task.ID, TaskID: task.ID, Type: "created", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	skipped, _, err := f.postEvent(t, ctx, binding, lcTaskEventBatch(f.root, "late-skip", TaskWakeEvent{TaskID: "done", Reason: "success"}, TaskWakeEvent{TaskID: "cancelled", Reason: "review"}, TaskWakeEvent{TaskID: "done", Reason: "router_event:step_observed"}))
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.svc.RunProjectDialogTurn(ctx, skipped, 0)
	if err != nil || !out.SkippedTaskEvent || f.agent.calls.Load() != 0 {
		t.Fatalf("skip=%+v err=%v calls=%d", out, err, f.agent.calls.Load())
	}
	receipt := f.receipt(t, "late-skip")
	if receipt.State != ProjectInboxProcessed || receipt.ProcessEvidence != projectTaskEventSkippedEvidence(skipped.ID) {
		t.Fatalf("receipt=%+v", receipt)
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	row, err := loadProjectInboxRow(ctx, tx, "late-skip")
	if err != nil {
		t.Fatal(err)
	}
	ok, err := matchesTaskWakeConfirmation(ctx, tx, row)
	tx.Rollback()
	if err != nil || !ok {
		t.Fatalf("wake confirmation=%v err=%v", ok, err)
	}
	out, err = f.svc.RunProjectDialogTurn(ctx, skipped, 0)
	if err != nil || !out.SkippedTaskEvent || f.agent.calls.Load() != 0 {
		t.Fatalf("replay=%+v err=%v", out, err)
	}
	var prompt string
	f.agent.set(func(a *lcTaskEventAgent) {
		a.run = func(_ context.Context, req RouterAgentRequest) { prompt = req.Prompt }
	})
	mixed, _, err := f.postEvent(t, ctx, binding, lcTaskEventBatch(f.root, "late-mixed", TaskWakeEvent{TaskID: "done", Reason: "review"}, TaskWakeEvent{TaskID: "pending", Reason: "review"}, TaskWakeEvent{TaskID: "cancelled", Reason: "task_failed"}, TaskWakeEvent{TaskID: "done", Reason: "router_event:gate_waiting"}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.RunProjectDialogTurn(ctx, mixed, 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(prompt, "task_id=done reason=review") || !strings.Contains(prompt, "task_id=pending") || !strings.Contains(prompt, "task_id=cancelled") || !strings.Contains(prompt, "router_event:gate_waiting") {
		t.Fatalf("projection: %s", prompt)
	}
	if f.agent.calls.Load() != 1 {
		t.Fatalf("calls=%d", f.agent.calls.Load())
	}
	row, err = loadProjectInboxRow(ctx, store.db, "late-mixed")
	if err != nil || row.body != mixed.Body {
		t.Fatalf("original changed err=%v", err)
	}
	_, err = f.svc.RunProjectDialogTurn(ctx, mixed, 0)
	if err == nil || f.agent.calls.Load() != 1 {
		t.Fatalf("duplicate err=%v calls=%d", err, f.agent.calls.Load())
	}
}

func TestProjectTaskEventLateRejectsBindingTamper(t *testing.T) {
	ctx := context.Background()
	f := newLCTaskEventFixture(t, "project-late-binding")
	binding := f.ensureBinding(t, f.ref)
	store := f.store(t)
	_, err := store.CreateTask(ctx, Task{ID: "done", RootID: f.root, Status: StatusSuccess}, TaskEvent{ID: "created-done", TaskID: "done", Type: "created", CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	msg, _, err := f.postEvent(t, ctx, binding, lcTaskEventBatch(f.root, "late-binding", TaskWakeEvent{TaskID: "done", Reason: "review"}))
	if err != nil {
		t.Fatal(err)
	}
	row, err := loadProjectInboxRow(ctx, store.db, "late-binding")
	if err != nil {
		t.Fatal(err)
	}
	payload, err := parseProjectTaskEventPayload(row.payloadJSON)
	if err != nil {
		t.Fatal(err)
	}
	payload.RootInstance = "different-instance"
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := projectInboxRequestHash(ProjectInboxRequest{Scope: ProjectInboxScope{RootID: binding.RootID, ProjectID: binding.ProjectID, SessionKey: binding.SessionKey}, Body: row.body, PayloadJSON: string(data), BindingVersion: binding.Revision})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `UPDATE project_inbox_messages SET payload_json=?,payload_hash=? WHERE request_id=?`, string(data), hash, "late-binding")
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.RunProjectDialogTurn(ctx, msg, 0)
	if !errors.Is(err, ErrProjectInboxTargetMismatch) || f.receipt(t, "late-binding").State != ProjectInboxReceived || f.agent.calls.Load() != 0 {
		t.Fatalf("tamper err=%v", err)
	}
}

func TestProjectTaskEventLateDispatcherReplay(t *testing.T) {
	ctx := context.Background()
	f := newLCTaskEventFixture(t, "project-late-dispatch")
	binding := f.ensureBinding(t, f.ref)
	_, err := f.store(t).CreateTask(ctx, Task{ID: "done", RootID: f.root, Status: StatusSuccess}, TaskEvent{ID: "created", TaskID: "done", Type: "created", CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = f.postEvent(t, ctx, binding, lcTaskEventBatch(f.root, "late-dispatch", TaskWakeEvent{TaskID: "done", Reason: "review"}))
	if err != nil {
		t.Fatal(err)
	}
	cancel, done := lcStartServe(t, f.svc, f.rs, binding)
	waitForCondition(t, func() bool { return f.receipt(t, "late-dispatch").State == ProjectInboxProcessed })
	lcStopServe(t, cancel, done)
	cancel, done = lcStartServe(t, f.svc, f.rs, binding)
	msg := f.postUser(t, "after-late", "下一步")
	waitForCondition(t, func() bool {
		r, err := f.store(t).ProjectInbox().GetReceipt(ctx, "dialog:"+msg.ID)
		return err == nil && r.State == ProjectInboxProcessed
	})
	lcStopServe(t, cancel, done)
	if f.agent.calls.Load() != 1 {
		t.Fatalf("calls=%d", f.agent.calls.Load())
	}
}

func TestLateEventUsesOriginalOutcome(t *testing.T) {
	f := newLCTaskEventFixture(t, "project-late-outcome")
	ctx, store := t.Context(), f.store(t)
	_, err := store.CreateTask(ctx, Task{ID: "done", RootID: f.root, Status: StatusSuccess}, TaskEvent{ID: "create", TaskID: "done", Type: "created", CreatedAt: time.Now()})
	must(t, err, "task")
	events := []projectTaskEventPayloadEvent{}
	add := func(kind RouterEventKind, key, payload string) {
		ev, _, err := NewRouterStore(store.db).InsertEvent(ctx, RouterEvent{RootID: f.root, TaskID: "done", RunID: "run", Kind: kind, InstanceKey: key, TurnID: key, PayloadJSON: payload})
		must(t, err, "event")
		events = append(events, projectTaskEventPayloadEvent{TaskID: "done", RunID: "run", Reason: "router_event:" + string(kind), EventID: ev.ID})
	}
	add(RouterEventTurnSettled, "ok", `{"failed":false}`)
	add(RouterEventTurnSettled, "error", `{"failed":true,"error":"failed check"}`)
	add(RouterEventGateDecided, "declined", `{"decision":"reject"}`)
	add(RouterEventWorkerRequest, "question", `{"requested_action":"answer"}`)
	review, err := f.svc.AppendWorkerRequestEvent(ctx, f.root, "done", "run", "project-review:r1", WorkerRequestPayload{RequestedAction: "project_review_result", WorkerSessionKey: projectReviewSessionKey("r1"), Target: map[string]any{"action_id": "r1", "status": "passed"}})
	must(t, err, "review event")
	events = append(events, projectTaskEventPayloadEvent{TaskID: "done", RunID: "run", EventID: review.ID, Reason: "router_event:worker_request"})
	got, err := projectTaskEventProjection(ctx, store.db, f.root, events)
	must(t, err, "project")
	if len(got) != 3 || got[0] != events[1] || got[1] != events[2] || got[2] != events[3] {
		t.Fatalf("wrong projection: %+v", got)
	}
}
