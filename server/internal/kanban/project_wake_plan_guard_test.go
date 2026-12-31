package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestProjectWakePlanGuards(t *testing.T) {
	for name, query := range map[string]string{
		"wrong_snapshot":   "UPDATE pending_asks SET action_precondition_json=json_set(action_precondition_json,'$.snapshot_hash','other')",
		"wrong_decider":    "UPDATE pending_asks SET decided_user_id='other'",
		"controller":       "UPDATE pending_asks SET decided_by='controller',decision_note='project-owner-policy-v1'",
		"wrong_action":     "UPDATE pending_asks SET execution_result_json=json_set(execution_result_json,'$.action_id','other')",
		"wrong_state":      "UPDATE pending_asks SET execution_result_json=json_set(execution_result_json,'$.state','failed')",
		"wrong_ref":        "UPDATE project_forward_refs SET project_id='other' WHERE kind='action_request'",
		"wrong_result":     "UPDATE pending_asks SET execution_result_json=json_set(execution_result_json,'$.run_id','other')",
		"wrong_generation": "UPDATE pending_asks SET action_precondition_json=json_set(action_precondition_json,'$.cutover_generation','3')",
		"wrong_effect":     "UPDATE task_events SET payload_json='{}' WHERE type='project_effect'",
		"wrong_receipt":    "UPDATE task_events SET payload_json=json_set(payload_json,'$.result.goal','other') WHERE type='project_management'",
		"claim_unknown":    "UPDATE project_task_cutover_claims SET state='unknown' WHERE effect_id IN (SELECT json_extract(action_payload_json,'$.action_id') FROM pending_asks)",
		"revision":         "UPDATE project_task_edit_state SET revision=revision+1",
		"dependencies":     "UPDATE project_task_edit_state SET depends_on_json='[]'",
		"binding":          "UPDATE project_contexts SET revision=revision+1 WHERE task_id='task-task-b'",
		"started":          "UPDATE tasks SET started_at='2026-12-30T00:00:00Z' WHERE id='task-task-a'",
		"archived":         "UPDATE tasks SET archived_at='2026-12-30T00:00:00Z' WHERE id='task-task-a'",
	} {
		t.Run(name, func(t *testing.T) {
			f := newPlanWake(t)
			f.approve(t, f.propose(f.deps))
			res, err := f.store.db.Exec(query)
			must(t, err, "change evidence")
			n, err := res.RowsAffected()
			if err != nil || n != 1 {
				t.Fatalf("unexpected mutation %d %v", n, err)
			}
			f.finish(0)
			f.finish(1)
			f.sweep(0)
			f.sweep(0)
		})
	}
}

func TestProjectWakePlanRequiresExecution(t *testing.T) {
	f := newPlanWake(t)
	a := f.propose(f.deps)
	f.finish(0)
	f.finish(1)
	f.sweep(0)
	claimed := claimResume(t, f.life, a)
	f.sweep(0)
	result, err := f.svc.ResumeApprovedProjectAction(t.Context(), claimed)
	must(t, err, "execute")
	f.sweep(0) // Both plan receipts exist, but successful execution is unconfirmed.
	_, err = f.life.CompleteTaskApprovalExecution(t.Context(), a.ID, PendingAskExecutionCompletion{
		ClaimToken: claimed.ExecutionClaimToken, Succeeded: true,
		Result: map[string]any{"processed": result.Processed, "run_id": result.RunID, "action_id": result.ActionID, "started": result.Started, "state": string(result.State)},
	})
	must(t, err, "record execution")
	f.sweep(1)
	f.consume(false)
	f.sweep(1)
	stamp := formatPendingAskTime(f.now.Add(time.Minute))
	for _, table := range []string{"tasks", "project_task_edit_state", "pending_asks"} {
		_, err = f.store.db.Exec("UPDATE "+table+" SET updated_at=?", stamp)
		must(t, err, "touch unrelated clocks")
	}
	f.sweep(1)
}

func TestProjectWakePlanSuperseded(t *testing.T) {
	f := newPlanWake(t)
	f.approve(t, f.propose(f.deps[:1]))
	f.sweep(1)
	f.consume(true)
	f.sweep(1)
	f.approve(t, f.propose(f.deps[1:]))
	f.sweep(2)
	f.consume(true)
	f.sweep(2)
	f.finish(0)
	f.sweep(2)
	f.finish(1)
	f.sweep(3)
	f.consume(false)
	f.sweep(3)
}

func TestProjectWakePlanStaleInFlight(t *testing.T) {
	checkStalePlan(t, false)
}

func checkStalePlan(t *testing.T, withError bool) {
	for _, name := range []string{"unblocked", "rebinding", "actor", "revised", "started", "paused", "stopped", "deferred", "archived", "question"} {
		t.Run(name, func(t *testing.T) {
			f := newPlanWake(t)
			ctx := t.Context()
			f.approve(t, f.propose(f.deps))
			if withError {
				f.setError(privateWakeError)
			}
			f.sweep(1)
			main := f.binds["main"]
			msg, err := nextProjectDialogMessage(ctx, f.store, main)
			must(t, err, "event")
			req, ok := projectTaskEventRequestID(msg)
			if !ok {
				t.Fatal("missing task receipt")
			}
			switch name {
			case "unblocked":
				f.finish(0)
				f.finish(1)
			case "actor":
				f.svc.SetApprovalUserProvider(func() string { return "operator-other" })
			case "rebinding":
				_, err = f.store.db.Exec("UPDATE project_contexts SET revision=revision+1 WHERE task_id=?", f.id)
			case "revised":
				_, err = f.store.db.Exec("UPDATE project_task_edit_state SET revision=revision+1")
			case "started":
				err = f.store.CreateRunflowAndSetEngine(ctx, &Runflow{ID: "started", TaskID: f.id, Revision: 1, Graph: wfDef(wfNode("agent", NodeKindAgent))})
			case "paused":
				err = f.store.AddEvent(ctx, TaskEvent{ID: "pause", TaskID: f.id, Type: "task_paused", Payload: "{}", CreatedAt: time.Now()})
			case "stopped":
				now := time.Now().UTC()
				err = writeStopScope(ctx, f.store.db, StopScope{ScopeID: "stop", RootID: f.rootID, TaskID: f.id, Kind: string(StopScopeCancelTask), State: StopScopeStateSealed, Actor: "operator", CreatedAt: now, UpdatedAt: now, ResultJSON: "{}"})
			case "deferred":
				svc, e := f.svc.ActivityServiceForRoot(f.rootID)
				must(t, e, "activity")
				_, _, err = svc.PostTaskMessage(ctx, TaskMessageInput{RootID: f.rootID, TaskID: f.id, Body: "later", Defer: true})
			case "question":
				_, err = NewPendingAskStore(f.store.db).CreatePendingAsk(ctx, PendingAskCreate{
					ID: "hold", TaskID: f.id, Source: PendingAskSourceRouter, Kind: PendingAskKindQuestion,
					SessionKey: RouterQuestionPendingAskSession(f.id),
					Questions:  []PendingAskQuestion{{ID: "q", Question: "Continue?", Options: []PendingAskOption{{ID: "a", Label: "yes"}, {ID: "b", Label: "no"}}}},
				})
			case "archived":
				_, err = f.store.db.Exec("UPDATE tasks SET archived_at='2026-12-30T00:00:00Z' WHERE id=?", f.id)
			}
			must(t, err, "change during prompt")
			err = f.svc.consumeProjectedDialogReceipt(ctx, main, msg, req, "dialog:"+msg.ID, msg.Body)
			if !errors.Is(err, errProjectProjectionChanged) {
				t.Fatalf("unexpected consume: %v", err)
			}
			f.next = func(context.Context, RouterAgentRequest) error { t.Error("stale plan reached model"); return nil }
			must(t, f.rs.dispatchProjectDialog(ctx, f.store, main, msg), "skip stale")
			receipt, err := f.store.ProjectInbox().GetReceipt(ctx, req)
			if err != nil || receipt.ProcessEvidence != projectTaskEventSkippedEvidence(msg.ID) {
				t.Fatalf("stale receipt %+v %v", receipt, err)
			}
			if name == "question" {
				f.sweep(1)
				f.sweep(2)
				f.errorNotice("awaiting_user")
				f.sweep(2)
			}
			if name == "unblocked" {
				f.sweep(1)
				f.sweep(2)
				f.consume(false)
				f.sweep(2)
			}
		})
	}
}

func TestProjectWakePlanNoOldApprovalAfterReopen(t *testing.T) {
	f := newPlanWake(t)
	f.finish(0)
	f.finish(1)
	f.approve(t, f.propose(f.deps))
	f.sweep(1)
	f.consume(false)
	f.sweep(1)
	must(t, f.store.ReopenTask(t.Context(), f.deps[0]), "reopen dependency")
	f.sweep(1)
	f.sweep(1)
	f.finish(0)
	f.sweep(2)
	f.consume(false)
	f.sweep(2)
}

func (f *planWakeFixture) restart() {
	t := f.t
	t.Helper()
	f.rs.Close()
	must(t, f.store.Close(), "close test db")
	f.svc.mu.Lock()
	delete(f.svc.stores, f.rootID)
	delete(f.svc.routers, f.rootID)
	f.svc.mu.Unlock()
	f.rs = f.svc.RouterServiceForRoot(f.rootID)
	t.Cleanup(f.rs.Close)
	f.store = f.rs.taskStore()
}

func TestProjectWakePlanRestart(t *testing.T) {
	f := newPlanWake(t)
	f.approve(t, f.propose(f.deps))
	f.sweep(1)
	f.consume(true)
	f.sweep(1)
	f.finish(0)
	f.finish(1)
	f.restart()
	f.sweep(2)
	f.consume(false)
	f.sweep(2)
	f.sweep(2)
}

func TestProjectWakePlanUnknown(t *testing.T) {
	f := newPlanWake(t)
	f.approve(t, f.propose(f.deps))
	f.sweep(1)
	main := f.binds["main"]
	msg, err := nextProjectDialogMessage(t.Context(), f.store, main)
	must(t, err, "read")
	request, _ := projectTaskEventRequestID(msg)
	must(t, f.svc.consumeProjectedDialogReceipt(t.Context(), main, msg, request, "dialog:"+msg.ID, msg.Body), "interrupt after consume")
	f.finish(0)
	f.finish(1)
	for range 3 {
		f.sweep(1)
	}
	r, err := f.store.ProjectInbox().GetReceipt(t.Context(), request)
	if err != nil || r.State != ProjectInboxConsumed {
		t.Fatalf("changed unknown %s %v", r.State, err)
	}
	f.checkUnknownCard()
}

func TestProjectWakePlanRevalidateBeforePost(t *testing.T) {
	f := newPlanWake(t)
	f.approve(t, f.propose(f.deps))
	check := f.interruptPlanPost()
	f.finish(0)
	f.finish(1)
	check()
	f.sweep(1)
	f.sweep(2)
	f.consume(false)
	f.sweep(2)
}

func (f *planWakeFixture) interruptPlanPost() func() {
	t, ctx := f.t, f.t.Context()
	_, err := f.store.db.Exec("CREATE TRIGGER interrupt_plan BEFORE INSERT ON project_inbox_messages BEGIN SELECT RAISE(ABORT,'interrupted before plan post'); END")
	must(t, err, "interrupt")
	user := f.svc.ApprovalUser()
	if err = f.svc.sweepTaskWake(ctx, f.store, user, f.now, nil); err == nil || !strings.Contains(err.Error(), "interrupted before plan post") {
		t.Fatalf("wrong interrupt: %v", err)
	}
	rows, err := f.store.taskWakeRows(ctx, user)
	must(t, err, "original")
	if len(rows) != 1 || rows[0].TaskID != f.id || rows[0].request == "" {
		t.Fatal("missing plan claim")
	}
	_, _, err = f.svc.taskWakeFact(ctx, f.store, &rows[0], f.now)
	must(t, err, "original fact")
	_, err = f.store.db.Exec("DROP TRIGGER interrupt_plan")
	must(t, err, "end fault")
	return func() {
		tx, err := f.store.db.Begin()
		must(t, err, "begin")
		check := checkProjectWakeDelivery(ctx, tx, rows, rows[0].request)
		must(t, tx.Rollback(), "rollback")
		if !errors.Is(check, ErrProjectCutoverTargetMismatch) {
			t.Fatalf("stale post: %v", check)
		}
	}
}

func TestProjectWakePlanDeferredInitial(t *testing.T) {
	f := newPlanWake(t)
	deferStart := false
	task, err := f.svc.CreateBoundProjectTask(t.Context(), CreateTaskInput{RootID: f.rootID, Name: "deferred", Input: "hold original instruction", StartImmediately: &deferStart}, f.binds["main"])
	must(t, err, "deferred intake")
	f.id = task.Task.ID
	f.tasks["task-a"] = f.id
	f.approve(t, f.propose(f.deps))
	f.finish(0)
	f.finish(1)
	f.sweep(0)
	f.setError(privateWakeError)
	f.sweep(0)
	msg, err := f.store.MessageQueue().GetMessage(t.Context(), "project-initial-"+f.id)
	must(t, err, "original queue")
	p, err := decodeTaskMessagePayload(msg.PayloadJSON)
	if err != nil || !p.Deferred || msg.Body != "hold original instruction" {
		t.Fatalf("lost deferral: %+v %v", msg, err)
	}
}
