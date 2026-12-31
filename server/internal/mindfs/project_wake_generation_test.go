package mindfs

import (
	"strings"
	"testing"
	"time"
)

func TestProjectWakeChangedGenerationWaitsForOriginalReceipt(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		name := "processed"
		if revoked {
			name = "revoked"
		}
		t.Run(name, func(t *testing.T) {
			f, id := lcWakeResumableProject(t)
			lcCutoverAddRun(t, f.e.store, id, "run-generation", RunflowNodeSuccess)
			_, err := f.e.store.db.ExecContext(f.ctx, `UPDATE runflow_nodes SET execution_gen=6 WHERE run_id=?`, "run-generation")
			must(t, err, "generation 6")
			f.sweepOK()
			request := f.requestFor(id)
			if request == "" || len(f.messages()) != 1 {
				t.Fatalf("missing initial project wake: request=%q messages=%d", request, len(f.messages()))
			}
			_, err = f.e.store.db.ExecContext(f.ctx, `UPDATE runflow_nodes SET execution_gen=7 WHERE run_id=?`, "run-generation")
			must(t, err, "generation 7")
			f.advance(time.Minute)
			f.sweepOK()
			f.sweepOK()
			if c, ok := f.claimFor(id, request); !ok || c.state != ProjectCutoverClaimClaimed {
				t.Fatalf("pending original claim: %+v", c)
			}
			if wakes := f.wakes(id); len(wakes) != 1 || wakes[0].status != "claimed" || len(f.messages()) != 1 {
				t.Fatalf("original request not preserved: wakes=%+v messages=%d", wakes, len(f.messages()))
			}
			if revoked {
				_, err = f.e.store.ProjectInbox().RevokeScope(f.ctx, ProjectInboxScope{RootID: f.root, ProjectID: f.main.ProjectID, SessionKey: f.main.SessionKey}, "test revoked")
				must(t, err, "revoke")
			} else {
				f.process(request)
			}
			f.advance(time.Minute)
			f.sweepOK()
			if c, ok := f.claimFor(id, request); !ok || c.state != ProjectCutoverClaimResolved {
				t.Fatalf("original claim unresolved: %+v", c)
			}
			f.sweepOK()
			f.sweepOK()
			if len(f.messages()) != 2 || f.requestFor(id) == request {
				t.Fatalf("new generation was not delivered exactly once: messages=%d request=%q", len(f.messages()), f.requestFor(id))
			}
		})
	}
}

// Abort the inbox insert after the project effect is claimed. On restart
// a newer generation must not reuse that request or leave a claim behind.
func TestProjectWakeChangedBeforeInbox(t *testing.T) {
	f, id := lcWakeResumableProject(t)
	store := f.e.store
	lcCutoverAddRun(t, store, id, "run-generation", RunflowNodeSuccess)
	must(t, store.ProjectInbox().ensureSchema(), "schema")
	_, err := store.db.Exec(`UPDATE runflow_nodes SET execution_gen=6 WHERE run_id='run-generation';
 CREATE TRIGGER abort_wake BEFORE INSERT ON project_inbox_messages BEGIN SELECT RAISE(ABORT,'crash before receive'); END`)
	must(t, err, "interrupt delivery")
	if err = f.sweep(); err == nil {
		t.Fatal("delivery unexpectedly succeeded")
	}
	old := f.requestFor(id)
	if c, ok := f.claimFor(id, old); !ok || c.state != ProjectCutoverClaimClaimed {
		t.Fatalf("missing claim %s %+v", old, c)
	}
	oldRows := lcWakeProjectRows(t, f, id)
	_, err = store.db.Exec("DROP TRIGGER abort_wake; UPDATE runflow_nodes SET execution_gen=7 WHERE run_id='run-generation'")
	must(t, err, "next generation")
	f.advance(time.Minute)
	f.sweepOK()
	if c, ok := f.claimFor(id, old); !ok || c.state != ProjectCutoverClaimResolved {
		t.Fatalf("stale claim %+v", c)
	}
	f.sweepOK()
	if len(f.messages()) != 1 || f.requestFor(id) == old {
		t.Fatal("missing replacement")
	}
	tx, err := store.db.Begin()
	must(t, err, "tx")
	defer tx.Rollback()
	if checkProjectWakeDelivery(f.ctx, tx, oldRows, old) == nil {
		t.Fatal("late send accepted")
	}
}

func TestProjectWakePartialBatchBeforeInbox(t *testing.T) {
	for _, mode := range []string{"archived", "frozen", "before-claim"} {
		t.Run(mode, func(t *testing.T) {
			f := lcNewWakeRouteFixture(t)
			const other = "task-active"
			f.createTask(other)
			f.bindTask(other, 1)
			for _, id := range []string{lcCutoverTaskID, other} {
				st := f.freeze(id, 0)
				f.switchProject(id, st.Generation)
				f.setTaskError(id, "unresolved")
			}
			store := f.e.store
			must(t, store.ProjectInbox().ensureSchema(), "schema")
			_, err := store.db.Exec("CREATE TRIGGER abort_batch BEFORE INSERT ON project_inbox_messages BEGIN SELECT RAISE(ABORT,'crash before receive'); END")
			must(t, err, "interrupt delivery")
			if err = f.sweep(); err == nil {
				t.Fatal("delivery unexpectedly succeeded")
			}
			req := f.requestFor(other)
			if req == "" || req != f.requestFor(lcCutoverTaskID) {
				t.Fatal("missing batch")
			}
			_, err = store.db.Exec("DROP TRIGGER abort_batch")
			must(t, err, "resume")
			if mode == "before-claim" {
				_, err = store.db.Exec("DELETE FROM project_task_cutover_claims WHERE effect_id=? AND task_id=?", req, lcCutoverTaskID)
				must(t, err, "before claim")
			}
			if mode == "frozen" {
				f.freeze(lcCutoverTaskID, 2)
			} else {
				_, err = store.db.Exec("UPDATE tasks SET archived_at=? WHERE id=?", formatProjectTime(f.now), lcCutoverTaskID)
				must(t, err, "archive")
			}
			f.advance(time.Minute)
			f.sweepOK()
			f.advance(time.Minute)
			f.sweepOK()
			if msgs := f.messages(); len(msgs) != 1 || !strings.Contains(msgs[0].Body, "task_id="+other) || strings.Contains(msgs[0].Body, "task_id="+lcCutoverTaskID) {
				t.Fatalf("unexpected batch %+v", msgs)
			}
		})
	}
}

func TestProjectWakeRechecksObservedAttemptAtPost(t *testing.T) {
	for _, gen := range []int{0, 6} {
		f, id := lcWakeResumableProject(t)
		store := f.e.store
		lcCutoverAddRun(t, store, id, "run-post", RunflowNodeSuccess)
		_, err := store.db.Exec("UPDATE runflow_nodes SET execution_gen=? WHERE run_id='run-post'", gen)
		must(t, err, "initial generation")
		must(t, store.ProjectInbox().ensureSchema(), "schema")
		_, err = store.db.Exec(`CREATE TRIGGER abort_first_post BEFORE INSERT ON project_inbox_messages BEGIN SELECT RAISE(ABORT,'hold'); END`)
		must(t, err, "hold")
		if err = f.sweep(); err == nil {
			t.Fatal("delivery unexpectedly succeeded")
		}
		rows := lcWakeProjectRows(t, f, id)
		if len(rows) != 1 {
			t.Fatalf("missing wake %+v", rows)
		}
		_, _, err = f.svc.taskWakeFact(f.ctx, store, &rows[0], f.now)
		must(t, err, "observation")
		check := func() error {
			tx, err := store.db.Begin()
			must(t, err, "tx")
			defer tx.Rollback()
			return checkProjectWakeDelivery(f.ctx, tx, rows, rows[0].request)
		}
		must(t, check(), "same observation")
		_, err = store.db.Exec("UPDATE runflow_nodes SET execution_gen=execution_gen+1 WHERE run_id='run-post'")
		must(t, err, "retry")
		if err = check(); err != ErrProjectCutoverTargetMismatch {
			t.Fatalf("old generation %d reached inbox: %v", gen, err)
		}
	}
}
