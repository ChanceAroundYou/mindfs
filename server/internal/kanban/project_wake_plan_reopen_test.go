package kanban

import (
	"context"
	"strings"
	"testing"
)

func (f *planWakeFixture) readyMessage() (ProjectDialogMessage, string) {
	f.t.Helper()
	msg, err := nextProjectDialogMessage(f.t.Context(), f.store, f.binds["main"])
	must(f.t, err, "ready message")
	req, ok := projectTaskEventRequestID(msg)
	if !ok || !strings.Contains(msg.Body, "task_id="+f.id+" reason=dependencies_ready ") || strings.Contains(msg.Body, "reason=plan_updated") {
		f.t.Fatalf("expected only current readiness for dependent: %s", msg.Body)
	}
	return msg, req
}

func TestProjectWakePlanReopenBetweenSweeps(t *testing.T) {
	for _, mode := range []string{"skipped", "processed", "restart"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := newPlanWake(t)
			f.finish(0)
			f.finish(1)
			f.approve(t, f.propose(f.deps))
			f.sweep(1)
			msg, old := f.readyMessage()
			if mode == "processed" {
				f.consume(false)
				f.sweep(1)
			}
			must(t, f.store.ReopenTask(ctx, f.deps[0]), "reopen")
			if mode != "processed" {
				f.next = func(context.Context, RouterAgentRequest) error {
					t.Error("obsolete readiness reached model")
					return nil
				}
				must(t, f.rs.dispatchProjectDialog(ctx, f.store, f.binds["main"], msg), "dispatch obsolete readiness")
				r, err := f.store.ProjectInbox().GetReceipt(ctx, old)
				must(t, err, "old receipt")
				if r.State != ProjectInboxProcessed || r.ProcessEvidence != projectTaskEventSkippedEvidence(msg.ID) {
					t.Fatalf("missing skip receipt %+v", r)
				}
				t.Log("previous readiness skipped, model calls=0")
			}
			// No sweep observes the blocked interval.
			f.finish(0)
			if mode == "restart" {
				f.restart()
			}
			if mode != "processed" {
				f.sweep(1)
			} // settle the original request
			f.sweep(2)
			_, current := f.readyMessage()
			if current == old {
				t.Fatal("replayed original request")
			}
			before := f.modelCalls()
			f.consume(false)
			f.sweep(2)
			// Rewriting an already successful status changes the completion time
			// but cannot create another readiness cycle.
			f.finish(0)
			f.finish(1)
			must(t, f.store.AddEvent(ctx, TaskEvent{ID: newID("event"), TaskID: f.deps[0], Type: "completed", Payload: "{}", CreatedAt: f.now}), "repeat completion")
			if mode == "restart" {
				f.restart()
			}
			for range 3 {
				f.sweep(2)
			}
			if calls := f.modelCalls() - before; calls != 1 {
				t.Fatalf("current readiness reached model %d times", calls)
			}
			t.Log("current readiness processed once, unchanged sweeps=3")
		})
	}
}

func (f *planWakeFixture) modelCalls() int {
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	return len(f.agent.seen)
}

// A different member of the same request may be current even when the
// dependent's old readiness was trimmed from the actual turn.
func TestProjectWakePlanReopenMixedBatch(t *testing.T) {
	f := newPlanWake(t)
	ctx, main := t.Context(), f.binds["main"]
	f.finish(0)
	f.finish(1)
	f.approve(t, f.propose(f.deps))
	sibling, err := f.svc.CreateBoundProjectTask(ctx, CreateTaskInput{RootID: f.rootID, Name: "independent"}, main)
	must(t, err, "independent")
	other := sibling.Task.ID
	must(t, f.store.UpdateTaskLastError(ctx, other, "unresolved"), "other action")
	f.sweep(2)
	msg, _ := f.readyMessage()
	want := "task_id=" + other + " reason=task_error"
	if !strings.Contains(msg.Body, want) {
		t.Fatal("expected a shared batch")
	}
	must(t, f.store.ReopenTask(ctx, f.deps[1]), "reopen second")
	var seen string
	f.next = func(_ context.Context, req RouterAgentRequest) error { seen = req.Prompt; return nil }
	must(t, f.rs.dispatchProjectDialog(ctx, f.store, main, msg), "project batch")
	if strings.Contains(seen, "task_id="+f.id+" reason=dependencies_ready") || !strings.Contains(seen, want) {
		t.Fatal("wrong member of mixed batch reached model")
	}
	f.finish(1)
	f.sweep(2)
	f.sweep(3)
	next, _ := f.readyMessage()
	if strings.Contains(next.Body, want) {
		t.Fatal("repeated independent item")
	}
	f.consume(false)
	f.sweep(3)
	f.sweep(3)
}

func TestProjectWakePlanReopenUnknown(t *testing.T) {
	f := newPlanWake(t)
	ctx := t.Context()
	f.finish(0)
	f.finish(1)
	f.approve(t, f.propose(f.deps))
	f.sweep(1)
	msg, request := f.readyMessage()
	must(t, f.svc.consumeProjectedDialogReceipt(ctx, f.binds["main"], msg, request, "dialog:"+msg.ID, msg.Body), "consume without receipt")
	must(t, f.store.ReopenTask(ctx, f.deps[1]), "reopen")
	f.finish(1)
	f.restart()
	for range 3 {
		f.sweep(1)
	}
	receipt, err := f.store.ProjectInbox().GetReceipt(ctx, request)
	if err != nil || receipt.State != ProjectInboxConsumed {
		t.Fatalf("lost unknown receipt: %+v %v", receipt, err)
	}
	f.checkUnknownCard()
}

func TestProjectWakePlanReopenPartial(t *testing.T) {
	f := newPlanWake(t)
	ctx := t.Context()
	f.finish(0)
	f.finish(1)
	f.approve(t, f.propose(f.deps))
	// Even the first observed readiness may already have a reopen receipt.
	must(t, f.store.ReopenTask(ctx, f.deps[1]), "reopen before first sweep")
	f.finish(1)
	f.sweep(1)
	f.consume(false)
	f.sweep(1)
	// Each dependency can reopen, including after a versioned ready notice.
	for round := range 2 {
		for _, id := range f.deps {
			must(t, f.store.ReopenTask(ctx, id), "reopen")
		}
		f.finish(round)
		f.sweep(1 + round)
		f.sweep(1 + round)
		f.finish(1 - round)
		f.sweep(2 + round)
		f.readyMessage()
		f.consume(false)
		f.sweep(2 + round)
	}
}

func TestProjectWakePlanReopenIsolation(t *testing.T) {
	f := newPlanWake(t)
	ctx := t.Context()
	f.finish(0)
	f.finish(1)
	f.approve(t, f.propose(f.deps[:1]))
	f.sweep(1)
	f.consume(false)
	f.sweep(1)
	// Historical service-only events cannot prove a fresh transition. A
	// later reopen of an unrelated task is not part of this approved plan.
	must(t, f.store.AddEvent(ctx, TaskEvent{ID: newID("event"), TaskID: f.deps[0], Type: "reopened", Payload: `{"from":"success","reason":"legacy"}`, CreatedAt: f.now}), "legacy event")
	must(t, f.store.ReopenTask(ctx, f.deps[1]), "other task")
	f.finish(1)
	f.sweep(1)
	f.restart()
	f.sweep(1)
}

// Failure to persist the transition must also roll back the state change.
func TestProjectWakePlanReopenAtomic(t *testing.T) {
	f := newPlanWake(t)
	ctx, id := t.Context(), f.deps[0]
	f.finish(0)
	_, err := f.store.db.Exec("CREATE TRIGGER fail_reopen BEFORE INSERT ON task_events WHEN NEW.type='reopened' BEGIN SELECT RAISE(ABORT,'no reopen receipt'); END")
	must(t, err, "inject failure")
	err = f.store.ReopenTask(ctx, id)
	if err == nil || !strings.Contains(err.Error(), "no reopen receipt") {
		t.Fatalf("unrecorded transition: %v", err)
	}
	task, err := f.store.GetTask(ctx, id)
	must(t, err, "read rolled back task")
	if task.Status != StatusSuccess {
		t.Fatalf("lost terminal status: %s", task.Status)
	}
	_, err = f.store.db.Exec("DROP TRIGGER fail_reopen")
	must(t, err, "clear fault")
	_, err = f.svc.Reopen(ctx, MoveInput{RootID: f.rootID, TaskID: id, Reason: "  corrected  "})
	must(t, err, "service reopen")
	must(t, f.store.ReopenTask(ctx, id), "idempotent store reopen")
	var n int
	var reason string
	must(t, f.store.db.QueryRow("SELECT count(*),json_extract(payload_json,'$.reason') FROM task_events WHERE task_id=? AND type='reopened'", id).Scan(&n, &reason), "read receipt")
	if n != 1 || reason != "corrected" {
		t.Fatalf("got %d events and reason %q", n, reason)
	}
}
