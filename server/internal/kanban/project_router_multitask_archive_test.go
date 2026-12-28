package kanban

import (
	"reflect"
	"testing"
	"time"
)

// Inspect the archive transaction before a sweep can apply the separate
// ordinary-session terminal policy. Only the fixture shares A's source ID
// with an observer in another root.
func TestProjectRouterMultitaskArchiveScope(t *testing.T) {
	f, a, b := multitaskWakePair(t)
	waitA, waitB := multitaskWait(t, f, a), multitaskWait(t, f, b)
	read := func(id string) ProjectWait {
		t.Helper()
		w, err := f.e.store.ProjectWait().GetWait(f.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	original := read(waitA)
	waits := f.e.store.ProjectWait()
	tx, err := f.e.store.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := waits.registerTaskWake(f.ctx, tx, f.root, a, TaskWakeTarget{UserID: "account", SessionKey: "ordinary-A"}, "", f.now); err != nil {
		t.Fatal(err)
	}
	for id, root := range map[string]string{"other-root-wait": "other-root", "prior-wait": f.root} {
		created, err := waits.insertWaitTx(f.ctx, tx, ProjectWaitRegistration{
			WaitID: id, RootID: root, ProjectID: original.ProjectID, SessionKey: original.SessionKey,
			OwnerRef: original.OwnerRef, Target: original.Target, Mode: original.Mode,
			Conditions: []ProjectWaitConditionSpec{{ConditionID: "change", SourceKind: taskWakeSource, SourceID: a}},
		}, f.now)
		if err != nil || !created {
			t.Fatalf("seed %s: created=%v err=%v", id, created, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := waits.CancelWait(f.ctx, "prior-wait", "earlier cancellation"); err != nil || !changed {
		t.Fatalf("seed history: changed=%v err=%v", changed, err)
	}
	rows, err := f.e.store.taskWakeRows(f.ctx, "account")
	if err != nil {
		t.Fatal(err)
	}
	var ordinary string
	for _, row := range rows {
		if row.TaskID == a && row.project == nil && row.target.SessionKey == "ordinary-A" {
			ordinary = row.waitID
		}
	}
	if ordinary == "" {
		t.Fatal("missing ordinary observer for A")
	}
	protected := []ProjectWait{read(ordinary), read("other-root-wait"), read("prior-wait"), read(waitB)}
	if err := f.e.store.UpdateTaskStatus(f.ctx, a, StatusSuccess, true); err != nil {
		t.Fatal(err)
	}
	var released ProjectWait
	for i := range 2 {
		if _, err := f.svc.ArchiveTask(f.ctx, ArchiveTaskInput{RootID: f.root, TaskID: a, Archived: true}); err != nil {
			t.Fatal(err)
		}
		f.restart()
		for _, want := range protected {
			if got := read(want.WaitID); !reflect.DeepEqual(got, want) {
				t.Fatalf("archive changed %s: %+v -> %+v", want.WaitID, want, got)
			}
		}
		if got := read(waitA); len(got.Conditions) != 1 || got.Conditions[0].SourceID != a {
			t.Fatalf("archive lost A's historical wait: %+v", got)
		} else if got.Status != ProjectWaitStatusCancelled || got.Conditions[0].Status != ProjectWaitConditionCancelled ||
			got.SettledAt.IsZero() || i > 0 && !reflect.DeepEqual(got, released) {
			t.Fatalf("expected one durable cancellation of A: %+v", got)
		} else {
			released = got
		}
	}
}

// Keep a real event at consumed by running the turn separately from the
// dispatcher's final acknowledgement. For the mismatch, deliberately feed
// B's evidence to the generic inbox store instead of the event confirmer.
func TestProjectRouterMultitaskArchiveReceipt(t *testing.T) {
	for _, phase := range []string{"active", "frozen"} {
		for _, state := range []string{"consumed", "wrong_evidence"} {
			t.Run(phase+"/"+state, func(t *testing.T) {
				f, a, b := multitaskWakePair(t)
				waitA, waitB := multitaskWait(t, f, a), multitaskWait(t, f, b)
				// Ordinary success is now settled atomically without a model.
				// Use a real exceptional event to exercise interrupted model delivery.
				f.setTaskError(a, "requires follow-up")
				f.sweepOK()
				req := f.requestFor(a)
				msg, err := nextProjectDialogMessage(f.ctx, f.e.store, f.main)
				if err != nil || req == "" || msg.ClientMessageID != projectTaskEventClientMessageID(req) {
					t.Fatalf("missing original event %s: %v", req, err)
				}
				if err := f.e.store.UpdateTaskStatus(f.ctx, a, StatusSuccess, true); err != nil {
					t.Fatal(err)
				}
				if phase == "frozen" {
					f.freeze(a, 2)
				}
				if _, err := f.svc.ArchiveTask(f.ctx, ArchiveTaskInput{RootID: f.root, TaskID: a, Archived: true}); err != nil {
					t.Fatal(err)
				}
				if _, err := f.svc.RunProjectDialogTurn(f.ctx, msg, 0); err != nil {
					t.Fatal(err)
				}
				receipt := f.receipt(req)
				if receipt.State != ProjectInboxConsumed || receipt.ProcessEvidence != "" || receipt.TurnID != "dialog:"+msg.ID {
					t.Fatalf("expected consumed A: %+v", receipt)
				}
				f.advance(time.Minute)
				f.sweepOK()
				if multitaskWait(t, f, b) != waitB {
					t.Fatal("A replaced B's subscription")
				}
				f.setTaskError(b, "independent B")
				f.sweepOK()
				reqB := f.requestFor(b)
				if reqB == "" || reqB == req {
					t.Fatalf("wrong B request: %q", reqB)
				}
				f.process(reqB)
				f.advance(time.Minute)
				f.sweepOK()
				bReceipt := f.receipt(reqB)
				bClaim, ok := f.claimFor(b, reqB)
				if !ok || bClaim.state != ProjectCutoverClaimResolved || bReceipt.State != ProjectInboxProcessed ||
					bReceipt.ProcessEvidence == "" || bReceipt.ProcessEvidence == projectTaskEventEvidence(msg.ID) {
					t.Fatalf("B did not settle independently: %+v %+v", bClaim, bReceipt)
				}
				if state == "wrong_evidence" {
					var changed bool
					receipt, changed, err = f.e.store.ProjectInbox().ConfirmProcessed(f.ctx,
						ProjectInboxProcessRequest{RequestID: req, Evidence: bReceipt.ProcessEvidence})
					if err != nil || !changed || receipt.State != ProjectInboxProcessed || receipt.ProcessEvidence != bReceipt.ProcessEvidence {
						t.Fatalf("failed to inject mismatched evidence: %+v %v", receipt, err)
					}
				}
				f.restart()
				for range 2 {
					f.advance(time.Minute)
					f.sweepOK()
				}
				if !reflect.DeepEqual(f.receipt(reqB), bReceipt) || !reflect.DeepEqual(f.receipt(req), receipt) ||
					len(f.messages()) != 2 || f.agent.calls.Load() != 2 || len(f.extern) != 0 {
					t.Fatal("unexpected replay or receipt change")
				}
				claim, ok := f.claimFor(a, req)
				rows := lcWakeProjectRows(t, f, a)
				t.Logf("A=%s request=%s receipt=%s claim=%s active=%d B=%s request=%s", a, req, receipt.State, claim.state, len(rows), b, reqB)
				if !ok || claim.gen != 2 || claim.state != ProjectCutoverClaimClaimed || len(f.claims(a)) != 1 ||
					len(rows) != 1 || rows[0].waitID != waitA || rows[0].request != req {
					t.Errorf("A settled without matching evidence: want=%q got=%q claim=%+v", projectTaskEventEvidence(msg.ID), receipt.ProcessEvidence, claim)
				}
			})
		}
	}
}

// An error can be in flight when the task finishes between sweeps. Restore
// each isolated mismatch before testing the next, then drain the same request.
func TestProjectRouterMultitaskArchiveRun(t *testing.T) {
	for _, phase := range []string{"active", "frozen"} {
		t.Run(phase, func(t *testing.T) {
			f, a, b := multitaskWakePair(t)
			waitA, waitB := multitaskWait(t, f, a), multitaskWait(t, f, b)
			run := &Runflow{ID: "run-a", TaskID: a, Revision: 1,
				Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "n", Name: "test", Kind: NodeKindAgent}}}}
			must(t, f.e.store.CreateRunflowAndSetEngine(f.ctx, run), "bind A run")
			f.setTaskError(a, "before completion")
			f.sweepOK()
			req := f.requestFor(a)
			if req == "" || f.receipt(req).State != ProjectInboxReceived {
				t.Fatal("missing A error")
			}
			must(t, f.e.store.UpdateTaskStatus(f.ctx, a, StatusSuccess, true), "complete A")
			if phase == "frozen" {
				f.freeze(a, 2)
			}
			_, err := f.svc.ArchiveTask(f.ctx, ArchiveTaskInput{RootID: f.root, TaskID: a, Archived: true})
			must(t, err, "archive A")
			f.process(req)
			receipt := f.receipt(req)
			msg := f.messages()[0]
			if receipt.TurnID != "dialog:"+msg.ID || receipt.ProcessEvidence != projectTaskEventEvidence(msg.ID) {
				t.Fatalf("missing original confirmation: %+v", receipt)
			}
			f.restart()
			for _, tc := range []struct {
				name, query, key string
				bad, good        any
			}{
				{"turn", "UPDATE project_inbox_messages SET turn_id=? WHERE request_id=?", req, "dialog:other", receipt.TurnID},
				{"request", "UPDATE project_dialog_messages SET client_message_id=? WHERE id=?", msg.ID, "task-event:other", msg.ClientMessageID},
				{"payload", "UPDATE project_inbox_messages SET payload_hash=? WHERE request_id=?", req, "other", receipt.PayloadHash},
				{"wake run", "UPDATE project_wait_wakeups SET run_id=? WHERE wait_id=?", waitA, "run-other", run.ID},
				{"run owner", "UPDATE runflows SET task_id=? WHERE id=?", run.ID, b, a},
				{"engine", "UPDATE task_execution_engines SET runflow_id=? WHERE task_id=?", a, "run-other", run.ID},
				{"generation", "UPDATE project_task_cutover_claims SET generation=? WHERE effect_id=?", req, 1, 2},
			} {
				change := func(value any) {
					t.Helper()
					res, err := f.e.store.db.ExecContext(f.ctx, tc.query, value, tc.key)
					must(t, err, "%s", tc.name)
					if n, err := res.RowsAffected(); err != nil || n != 1 {
						t.Fatalf("%s changed %d rows: %v", tc.name, n, err)
					}
				}
				change(tc.bad)
				f.advance(time.Minute)
				f.sweepOK()
				claim, ok := f.claimFor(a, req)
				rows := lcWakeProjectRows(t, f, a)
				if !ok || claim.state != ProjectCutoverClaimClaimed || len(rows) != 1 || rows[0].waitID != waitA || rows[0].request != req {
					t.Fatalf("%s mismatch changed A: %+v %+v", tc.name, claim, rows)
				}
				change(tc.good)
			}
			for range 2 {
				f.restart()
				f.advance(time.Minute)
				f.sweepOK()
				claim, ok := f.claimFor(a, req)
				wakes := f.wakes(a)
				if !ok || claim.state != ProjectCutoverClaimResolved || claim.gen != 2 || len(f.claims(a)) != 1 ||
					len(wakes) != 1 || wakes[0].status != "done" || wakes[0].request != req || len(lcWakeProjectRows(t, f, a)) != 0 ||
					multitaskWait(t, f, b) != waitB || !reflect.DeepEqual(f.receipt(req), receipt) ||
					f.agent.calls.Load() != 1 || len(f.messages()) != 1 || len(f.extern) != 0 {
					t.Fatalf("expected one settlement without rearm: %+v %+v", claim, wakes)
				}
			}
		})
	}
}

// A pre-cutover observer can already have a project-side claim. Archiving
// must not discard its wake through the ordinary session's close path.
func TestProjectRouterMultitaskArchiveRoutedObserver(t *testing.T) {
	f, task, _ := lcWakeRouteDrainSetup(t, "before archive")
	req := f.requestFor(task)
	must(t, f.e.store.UpdateTaskStatus(f.ctx, task, StatusSuccess, true), "complete")
	_, err := f.e.store.SetTaskArchived(f.ctx, task, true)
	must(t, err, "archive")
	f.restart()
	f.advance(time.Minute)
	f.sweepOK()
	wakes := f.wakes(task)
	if len(wakes) != 1 || wakes[0].status != "claimed" || wakes[0].request != req || f.receipt(req).State != ProjectInboxReceived {
		t.Fatalf("lost project delivery before confirmation: %+v", wakes)
	}
	f.process(req)
	// Reopen between the two durable writes: recover only the original wake.
	receipt := f.receipt(req)
	evidence, err := taskWakeClaimEvidenceJSON(ProjectCutoverSideProject, req, TaskWakeDelivered, &receipt)
	must(t, err, "claim evidence")
	_, err = f.e.co().SettleExecution(f.ctx, ProjectCutoverSettleRequest{
		RootID: f.root, TaskID: task, Side: ProjectCutoverSideProject, EffectID: req,
		Outcome: ProjectCutoverOutcomeResolved, EvidenceJSON: evidence,
	})
	must(t, err, "resolve original claim")
	f.restart()
	f.advance(time.Minute)
	f.sweepOK()
	wakes = f.wakes(task)
	rows, err := f.e.store.taskWakeRows(f.ctx, "account")
	must(t, err, "read waits")
	if len(wakes) != 1 || wakes[0].status != "done" || wakes[0].request != req || len(rows) != 0 ||
		len(f.messages()) != 1 || f.agent.calls.Load() != 1 || len(f.extern) != 0 {
		t.Fatalf("unexpected recovery: %+v %+v", wakes, rows)
	}
}
