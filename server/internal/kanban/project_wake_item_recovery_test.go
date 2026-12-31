package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func checkUnpostedItem(t *testing.T, store *TaskStore, task string) {
	t.Helper()
	var status, request string
	must(t, store.db.QueryRow("SELECT status,claimed_by FROM project_wait_wakeups WHERE source_id=? ORDER BY rowid DESC LIMIT 1", task).Scan(&status, &request), "unposted wake")
	_, err := store.ProjectInbox().GetReceipt(t.Context(), request)
	if request == "" || status != "cancelled" || !errors.Is(err, ErrProjectInboxNotFound) {
		t.Fatalf("unposted status=%q receipt error=%v", status, err)
	}
}

func TestProjectWakeItemUnposted(t *testing.T) {
	t.Run("parked", func(t *testing.T) {
		f, task := lcWakeResumableProject(t)
		f.setTaskError(task, "earlier")
		f.sweepOK()
		dispatchWakeItem(t, f, "reason=task_error")
		f.advance(time.Minute)
		f.sweepOK()
		prior := lcWakeProjectRows(t, f, task)[0].cursor
		parkProjectAttempt(t, f, task, 7, "blocked")
		_, err := f.e.store.db.Exec("CREATE TRIGGER stop_parked BEFORE INSERT ON project_inbox_messages BEGIN SELECT RAISE(ABORT,'interrupt parked'); END")
		must(t, err, "fault before inbox")
		if err = f.sweep(); err == nil || !strings.Contains(err.Error(), "interrupt parked") {
			t.Fatalf("missing fault: %v", err)
		}
		_, err = f.e.store.db.Exec("DROP TRIGGER stop_parked")
		must(t, err, "end fault")
		f.restart()
		release := holdWakeQuestion(t, f.e.store, task)
		f.advance(time.Minute)
		f.sweepOK()
		checkUnpostedItem(t, f.e.store, task)
		rows := lcWakeProjectRows(t, f, task)
		if prior == "" || len(rows) != 1 || rows[0].cursor != prior || rows[0].wakeID != "" {
			t.Fatal("lost prior acknowledgement")
		}
		release()
		f.sweepOK()
		dispatchWakeItem(t, f, "reason=node_parked")
		for range 3 {
			f.advance(time.Minute)
			f.sweepOK()
		}
		if len(f.messages()) != 2 || f.agent.calls.Load() != 2 {
			t.Fatal("repeated pre-inbox wake")
		}
	})
	t.Run("plan", func(t *testing.T) {
		f := newPlanWake(t)
		f.finish(0)
		f.finish(1)
		f.approve(t, f.propose(f.deps))
		check := f.interruptPlanPost()
		must(t, f.store.ReopenTask(t.Context(), f.deps[0]), "reopen before delivery")
		check()
		f.restart()
		f.sweep(1)
		checkUnpostedItem(t, f.store, f.id)
		f.sweep(2)
		f.consumeNotice("plan_updated", "", true, true)
		f.sweep(2)
		f.finish(0)
		f.sweep(3)
		f.consumeNotice("dependencies_ready", "", true, false)
		for range 3 {
			f.sweep(3)
		}
	})
}

func dispatchWakeItem(t *testing.T, f *lcWakeRouteFixture, item string) {
	t.Helper()
	msg, err := nextProjectDialogMessage(f.ctx, f.e.store, f.main)
	must(t, err, "next item")
	req, ok := projectTaskEventRequestID(msg)
	if !ok {
		t.Fatal("missing request")
	}
	before := f.agent.calls.Load()
	f.agent.set(func(a *lcTaskEventAgent) {
		a.run = func(_ context.Context, r RouterAgentRequest) {
			if strings.Count(r.Prompt, item) != 1 {
				t.Errorf("expected one %s", item)
			}
		}
	})
	must(t, f.rs.dispatchProjectDialog(f.ctx, f.e.store, f.main, msg), "dispatch")
	r := f.receipt(req)
	if f.agent.calls.Load() != before+1 || r.State != ProjectInboxProcessed || r.ProcessEvidence != projectTaskEventEvidence(msg.ID) {
		t.Fatalf("missing original turn for %s: %+v", item, r)
	}
}

func TestProjectWakeItemResume(t *testing.T) {
	for _, mode := range []string{"filtered", "processed", "legacy_no_evidence"} {
		t.Run(mode, func(t *testing.T) {
			f, task := lcWakeResumableProject(t)
			parkProjectAttempt(t, f, task, 7, "blocked")
			f.sweepOK()
			req := f.requestFor(task)
			if mode == "legacy_no_evidence" {
				_, err := f.e.store.db.Exec("UPDATE project_waits SET trigger_evidence_json='' WHERE wait_id IN (SELECT wait_id FROM project_wait_wakeups WHERE claimed_by=?)", req)
				must(t, err, "legacy cursor")
			}
			if mode == "processed" {
				dispatchWakeItem(t, f, "reason=node_parked")
			} else {
				release := holdWakeQuestion(t, f.e.store, task)
				msg, err := nextProjectDialogMessage(f.ctx, f.e.store, f.main)
				must(t, err, "parked")
				must(t, f.rs.dispatchProjectDialog(f.ctx, f.e.store, f.main, msg), "skip")
				if f.agent.calls.Load() != 0 || f.receipt(req).ProcessEvidence != projectTaskEventSkippedEvidence(msg.ID) {
					t.Fatal("skipped event ran")
				}
				release()
			}
			f.advance(time.Minute)
			f.sweepOK()
			lcWakeControl(t, f, task, StatusPending, "task_paused")
			f.sweepOK()
			f.restart()
			f.sweepOK()
			if len(f.messages()) != 1 || len(lcWakeProjectRows(t, f, task)) != 0 {
				t.Fatal("woke while paused")
			}
			lcWakeControl(t, f, task, StatusPending, "resumed")
			f.sweepOK()
			want := 1
			if mode == "filtered" {
				want++
				dispatchWakeItem(t, f, "reason=node_parked")
			}
			for range 3 {
				f.advance(time.Minute)
				f.sweepOK()
			}
			if len(f.messages()) != want {
				t.Fatalf("messages=%d want=%d", len(f.messages()), want)
			}
		})
	}
}

// Exercise an in-flight idle observation created by the previous release.
func TestProjectWakeItemLegacyPlan(t *testing.T) {
	f := newPlanWake(t)
	ctx := t.Context()
	f.finish(0)
	f.finish(1)
	f.approve(t, f.propose(f.deps))
	f.sweep(1)
	msg, req := f.readyMessage()
	_, err := f.store.db.Exec(`UPDATE project_waits SET trigger_evidence_json='{"prior_idle_cursor":""}'
 WHERE wait_id IN (SELECT wait_id FROM project_wait_wakeups WHERE claimed_by=?)`, req)
	must(t, err, "previous evidence format")
	must(t, f.store.ReopenTask(ctx, f.deps[0]), "reopen")
	f.restart()
	before := f.modelCalls() // the proposal itself used a project turn
	must(t, f.rs.dispatchProjectDialog(ctx, f.store, f.binds["main"], msg), "skip legacy readiness")
	r, err := f.store.ProjectInbox().GetReceipt(ctx, req)
	must(t, err, "receipt")
	if r.State != ProjectInboxProcessed || r.ProcessEvidence != projectTaskEventSkippedEvidence(msg.ID) || f.modelCalls() != before {
		t.Fatalf("legacy receipt=%+v extra calls=%d", r, f.modelCalls()-before)
	}
	t.Logf("legacy prior_idle_cursor: proposal calls=%d skipped readiness calls=%d", before, f.modelCalls()-before)
	f.sweep(1)
	f.sweep(2)
	f.consumeNotice("plan_updated", "", true, true)
	for range 3 {
		f.sweep(2)
	}
}
