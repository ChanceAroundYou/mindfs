package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"mindfs/server/internal/agent/types"
)

func TestDeferredEligibilityRechecksUserAndTask(t *testing.T) {
	ctx := t.Context()
	f := nativeDialogFixture(t, "deferred_eligibility", nil)
	b := f.binds["main"]
	f.svc.SetApprovalUserProvider(func() string { return "owner" })
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	grant := &ProjectDialogReadGrant{WorkspaceOwner: true, ActorID: "owner", RootID: f.rootID, ProjectID: b.ProjectID, RootPath: root.RootPath, RootInstance: b.RootInstance, Revision: b.Revision, MandateGeneration: 1, DecisionVersion: 1, Capability: lcVerifiedReadCap()}
	f.svc.SetProjectDialogReadGrantSource(eventOwnerSource{grant})
	user, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", ClientMessageID: "origin", Body: "处理任务"})
	if err != nil {
		t.Fatal(err)
	}
	rid := projectDialogInboxRequestID(user.ID)
	if err = f.svc.consumeProjectDialogReceipt(ctx, b, user, rid, rid); err != nil {
		t.Fatal(err)
	}
	task, _, _, err := f.svc.CreateBoundProjectTaskOnce(WithProjectTaskSplit(ctx, ProjectTaskSplit{MessageID: user.ID, Sequence: 0}), CreateTaskInput{RootID: f.rootID, Name: "work", Input: user.Body}, b)
	if err != nil {
		t.Fatal(err)
	}
	event, _, err := f.svc.PostProjectTaskEvent(ctx, b, lcTaskEventBatch(f.rootID, "original", TaskWakeEvent{TaskID: task.Task.ID, Reason: "progress"}))
	if err != nil {
		t.Fatal(err)
	}
	if err = f.svc.consumeProjectDialogReceipt(ctx, b, event, "original", "dialog:"+event.ID); err != nil {
		t.Fatal(err)
	}
	_, _, err = f.store.ProjectInbox().ConfirmProcessed(ctx, ProjectInboxProcessRequest{RequestID: "original", Evidence: projectTaskEventEvidence(event.ID)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.store.db.ExecContext(ctx, `UPDATE project_dialog_messages SET state='deferred_by_input' WHERE id=?`, event.ID)
	if err != nil {
		t.Fatal(err)
	}
	check := func() error {
		tx, err := f.store.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		_, err = deferredEligibility(ctx, tx, b, event.ID, 0, "")
		return err
	}
	if err = check(); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("pending user: %v", err)
	}
	if err = commitProjectDialogAnswer(ctx, f.store, user, "已确认"); err != nil {
		t.Fatal(err)
	}
	if err = check(); err != nil {
		t.Fatalf("processed user: %v", err)
	}
	if _, err = f.store.db.ExecContext(ctx, `UPDATE project_inbox_messages SET state='revoked' WHERE request_id=?`, rid); err != nil {
		t.Fatal(err)
	}
	if err = check(); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("revoked user: %v", err)
	}
	if _, err = f.store.db.ExecContext(ctx, `UPDATE project_inbox_messages SET state='processed' WHERE request_id=?`, rid); err != nil {
		t.Fatal(err)
	}
	queued, err := f.rs.enqueueDeferredProjectEvent(ctx, f.store, b)
	if err != nil || !queued {
		t.Fatalf("first enqueue: %v %v", queued, err)
	}
	newer, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", ClientMessageID: "newer", Body: "先核实再继续"})
	if err != nil {
		t.Fatal(err)
	}
	writeResult := make(chan error, 1)
	f.agent.mu.Lock()
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		turn, ok := ProjectContextTurnFromContext(ctx)
		if ok && turn.background {
			wrapped := turn.guardBackgroundWrites([]RouterToolSpec{{Name: "project_update_task", Class: RouterToolWrite, Mutability: RouterToolMutable, Handler: func(ctx context.Context, _ json.RawMessage) (string, error) {
				_, e := f.store.db.ExecContext(ctx, `UPDATE tasks SET name='verified' WHERE id=?`, task.Task.ID)
				return "ok", e
			}}})
			raw := json.RawMessage(fmt.Sprintf(`{"task":"#%d"}`, task.Task.TaskNumber))
			_, e := wrapped[0].Handler(ctx, raw)
			writeResult <- e
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
	}
	f.agent.mu.Unlock()
	cancel, done := lcStartServe(t, f.svc, f.rs, b)
	defer cancel()
	select {
	case err := <-done:
		t.Fatalf("dispatcher stopped before reconciliation: %v", err)
	case e := <-writeResult:
		if e != nil {
			t.Fatalf("task selector write: %v", e)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("no reconciliation write")
	}
	waitForCondition(t, func() bool {
		r, err := f.store.ProjectInbox().GetReceipt(ctx, deferredRequest(event.ID, task.Task.ID, newer.Sequence))
		return err == nil && r.State == ProjectInboxProcessed
	})
	lcStopServe(t, cancel, done)
	var state string
	if err = f.store.db.QueryRowContext(ctx, `SELECT state FROM project_dialog_messages WHERE id=?`, event.ID).Scan(&state); err != nil || state != "handed_off" {
		t.Fatalf("original state %q: %v", state, err)
	}
	// A dispatcher restart cannot enqueue another reconciliation.
	queued, err = f.rs.enqueueDeferredProjectEvent(ctx, f.store, b)
	if err != nil || queued {
		t.Fatalf("duplicate: queued=%v err=%v", queued, err)
	}
	// A later terminal state prevents another reconciliation.
	if _, err = f.store.db.ExecContext(ctx, `UPDATE project_dialog_messages SET state='deferred_by_input' WHERE id=?`, event.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.db.ExecContext(ctx, `UPDATE tasks SET status='success' WHERE root_id=? AND id=?`, f.rootID, task.Task.ID); err != nil {
		t.Fatal(err)
	}
	if err = check(); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("terminal task: %v", err)
	}
}

func TestDeferredBatchDoesNotBlockAnotherTask(t *testing.T) {
	ctx := t.Context()
	f := nativeDialogFixture(t, "deferred_multi", nil)
	b := f.binds["main"]
	post := func(source, timeline string) ProjectDialogMessage {
		user, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Origin: ProjectDialogOriginUser, Source: source, Timeline: timeline, ClientMessageID: source, Body: "处理原任务"})
		must(t, err, "post")
		rid := projectDialogInboxRequestID(user.ID)
		must(t, f.svc.consumeProjectDialogReceipt(ctx, b, user, rid, rid), "consume")
		return user
	}
	user := post("workspace", "project-main")
	var events []TaskWakeEvent
	for seq := range 2 {
		task, _, _, err := f.svc.CreateBoundProjectTaskOnce(WithProjectTaskSplit(ctx, ProjectTaskSplit{MessageID: user.ID, Sequence: seq, Goal: fmt.Sprint(seq)}), CreateTaskInput{RootID: f.rootID, Name: fmt.Sprint("work", seq), Input: user.Body}, b)
		must(t, err, "create")
		events = append(events, TaskWakeEvent{TaskID: task.Task.ID, Reason: "success"})
	}
	must(t, commitProjectDialogAnswer(ctx, f.store, user, "已安排"), "answer")
	pending := post("task:"+events[0].TaskID, "task-instruction")
	event, _, err := f.svc.PostProjectTaskEvent(ctx, b, lcTaskEventBatch(f.rootID, "multi", events...))
	must(t, err, "event")
	must(t, f.rs.dispatchProjectDialog(ctx, f.store, b, event), "dispatch")
	failOnNewInput := true
	check := func(expected string) {
		t.Helper()
		queued, err := f.rs.enqueueDeferredProjectEvent(ctx, f.store, b)
		if err != nil || queued != (expected != "") {
			t.Fatalf("wanted %q, queued %t err %v", expected, queued, err)
		}
		if !queued {
			return
		}
		msg, err := scanNextProjectDialog(ctx, f.store, b, false)
		must(t, err, "next")
		rid, ok := projectTaskEventRequestID(msg)
		row, err := loadProjectInboxRow(ctx, f.store.db, rid)
		must(t, err, "load")
		payload, err := parseProjectTaskEventPayload(row.payloadJSON)
		if !ok || err != nil || len(payload.Events) != 1 || payload.Events[0].TaskID != expected {
			t.Fatalf("unexpected wake %+v %v", payload, err)
		}
		if failOnNewInput {
			f.agent.run = func(ctx context.Context, _ RouterAgentRequest) (RouterAgentResult, error) {
				change := post("task:"+expected, "task-instruction")
				must(t, commitProjectDialogAnswer(ctx, f.store, change, "按新要求核对"), "new user")
				return RouterAgentResult{}, types.ErrProjectProviderUnavailable
			}
			if err := f.rs.dispatchProjectDialog(ctx, f.store, b, msg); !errors.Is(err, types.ErrProjectProviderUnavailable) {
				t.Fatal(err)
			}
			f.agent.run = nil
			failOnNewInput = false
			return
		}
		must(t, f.rs.dispatchProjectDialog(ctx, f.store, b, msg), "deliver")
	}
	check(events[1].TaskID) // A new user message supersedes this failed check.
	check(events[1].TaskID)
	check("")
	must(t, commitProjectDialogAnswer(ctx, f.store, pending, "已处理"), "resolve")
	check(events[0].TaskID)
	check("")
}
