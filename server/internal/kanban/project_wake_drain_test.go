package kanban

import (
	"errors"
	"testing"
	"time"
)

// Project Router 8b 本机单任务试点收尾（G-WTQ）：冻结后按原收据结清在途
// 唤醒。只读核对原请求、原任务与代次证据后结清原认领；收到/消费不是处理。

func lcWakeRouteDrainSetup(t *testing.T, errText string) (*lcWakeRouteFixture, string, ProjectCutoverState) {
	t.Helper()
	f := lcNewWakeRouteFixture(t)
	task := lcCutoverTaskID
	st := f.freeze(task, 0)
	st = f.switchProject(task, st.Generation)
	if st.Owner != ProjectCutoverSideProject || st.Phase != ProjectCutoverPhaseActive {
		t.Fatalf("switch = %+v", st)
	}
	f.setTaskError(task, errText)
	f.sweepOK()
	return f, task, st
}

func lcWakeDrainState(t *testing.T, f *lcWakeRouteFixture, task string) ProjectCutoverState {
	t.Helper()
	st, err := f.e.store.ProjectCutover().CurrentOwner(f.ctx, ProjectCutoverQuery{
		RootID: f.root, TaskID: task, Binding: f.binds[task],
	})
	if err != nil {
		t.Fatalf("CurrentOwner(%s): %v", task, err)
	}
	return st
}

func lcWakeDrainExpectBlocked(t *testing.T, f *lcWakeRouteFixture, task string, gen int64, request string, calls int64) {
	t.Helper()
	claim, ok := f.claimFor(task, request)
	if !ok || claim.state != ProjectCutoverClaimClaimed && claim.state != ProjectCutoverClaimUnknown {
		t.Fatalf("claim for %s/%s = %+v ok=%t, want unresolved", task, request, claim, ok)
	}
	st := lcWakeDrainState(t, f, task)
	if st.UnresolvedClaims != 1 {
		t.Fatalf("unresolved claims = %d, want 1", st.UnresolvedClaims)
	}
	_, err := f.e.co().RollbackToLegacy(f.ctx, ProjectCutoverRequest{
		RootID: f.root, TaskID: task, Binding: f.binds[task], ExpectedGeneration: gen,
	})
	if !errors.Is(err, ErrProjectCutoverPendingEffects) {
		t.Fatalf("rollback while blocked: err=%v, want pending effects", err)
	}
	if len(f.extern) != 0 || len(f.messages()) != 1 || f.agent.calls.Load() != calls {
		t.Fatalf("blocked drain delivered: extern=%d msgs=%d calls=%d",
			len(f.extern), len(f.messages()), f.agent.calls.Load())
	}
	for _, w := range f.wakes(task) {
		if w.request == request && w.status == "cancelled" {
			t.Fatalf("blocked drain cleared original wakeup: %+v", f.wakes(task))
		}
	}
}

func TestLCProjectWakeDrain(t *testing.T) {
	t.Run("received_then_frozen_settles_after_original_processed", func(t *testing.T) {
		f, task, _ := lcWakeRouteDrainSetup(t, "drain-core")
		req := f.requestFor(task)
		if req == "" || f.receipt(req).State != ProjectInboxReceived {
			t.Fatalf("request=%q receipt=%+v", req, f.receipt(req))
		}
		frozen := f.freeze(task, 2)
		if frozen.Generation != 3 || frozen.Phase != ProjectCutoverPhaseFrozen || frozen.UnresolvedClaims != 1 {
			t.Fatalf("freeze = %+v", frozen)
		}

		// 重启扫尾在收到但未处理时必须保持阻塞，不能把收到当处理。
		f.restart()
		f.advance(time.Minute)
		f.sweepOK()
		lcWakeDrainExpectBlocked(t, f, task, frozen.Generation, req, 0)

		f.process(req)
		if f.agent.calls.Load() != 1 || f.receipt(req).State != ProjectInboxProcessed {
			t.Fatalf("processed receipt=%+v calls=%d", f.receipt(req), f.agent.calls.Load())
		}
		f.restart()
		f.advance(time.Minute)
		f.sweepOK()

		claim, ok := f.claimFor(task, req)
		if !ok || claim.state != ProjectCutoverClaimResolved || claim.side != ProjectCutoverSideProject || claim.gen != 2 {
			t.Fatalf("drained claim = %+v ok=%t", claim, ok)
		}
		if st := lcWakeDrainState(t, f, task); st.UnresolvedClaims != 0 {
			t.Fatalf("unresolved claims after drain = %d", st.UnresolvedClaims)
		}
		wakes := f.wakes(task)
		if len(wakes) != 1 || wakes[0].status != "done" || wakes[0].request != req {
			t.Fatalf("wakes after drain = %+v", wakes)
		}
		if len(f.extern) != 0 || len(f.messages()) != 1 || f.agent.calls.Load() != 1 {
			t.Fatalf("drain delivered: extern=%d msgs=%d calls=%d",
				len(f.extern), len(f.messages()), f.agent.calls.Load())
		}

		st := f.rollbackLegacy(task, frozen.Generation)
		if st.Owner != ProjectCutoverSideLegacy || st.Phase != ProjectCutoverPhaseActive {
			t.Fatalf("rollback = %+v", st)
		}
		f.advance(time.Minute)
		f.sweepOK()
		if len(f.extern) != 0 || len(f.messages()) != 1 || f.agent.calls.Load() != 1 {
			t.Fatalf("rollback sweep delivered: extern=%d msgs=%d calls=%d",
				len(f.extern), len(f.messages()), f.agent.calls.Load())
		}
	})

	t.Run("consumed_without_processed_stays_blocked", func(t *testing.T) {
		f, task, _ := lcWakeRouteDrainSetup(t, "drain-consumed")
		req := f.requestFor(task)
		frozen := f.freeze(task, 2)
		if _, err := f.e.store.db.ExecContext(f.ctx,
			`UPDATE project_inbox_messages SET state='consumed', consumed_at=? WHERE request_id=?`,
			formatProjectWaitTime(f.now), req); err != nil {
			t.Fatalf("mark consumed: %v", err)
		}
		f.restart()
		f.advance(time.Minute)
		f.sweepOK()
		lcWakeDrainExpectBlocked(t, f, task, frozen.Generation, req, 0)
		if r := f.receipt(req); r.State != ProjectInboxConsumed {
			t.Fatalf("receipt = %+v", r)
		}
	})

	t.Run("missing_receipt_evidence_stays_blocked", func(t *testing.T) {
		f, task, _ := lcWakeRouteDrainSetup(t, "drain-missing")
		req := f.requestFor(task)
		frozen := f.freeze(task, 2)
		f.process(req)
		if _, err := f.e.store.db.ExecContext(f.ctx,
			`DELETE FROM project_inbox_messages WHERE request_id=?`, req); err != nil {
			t.Fatalf("delete inbox row: %v", err)
		}
		f.restart()
		f.advance(time.Minute)
		f.sweepOK()
		lcWakeDrainExpectBlocked(t, f, task, frozen.Generation, req, 1)
	})

	t.Run("stale_generation_evidence_stays_blocked", func(t *testing.T) {
		f, task, _ := lcWakeRouteDrainSetup(t, "drain-stale")
		req := f.requestFor(task)
		frozen := f.freeze(task, 2)
		f.bindTask(task, 2)
		rebound := f.freeze(task, frozen.Generation)
		if rebound.Generation != 4 || rebound.UnresolvedClaims != 1 {
			t.Fatalf("rebound freeze = %+v", rebound)
		}
		f.process(req)
		f.restart()
		f.advance(time.Minute)
		f.sweepOK()
		lcWakeDrainExpectBlocked(t, f, task, rebound.Generation, req, 1)
	})

	t.Run("stale_task_update_preserves_claim_until_processed", func(t *testing.T) {
		f, task, _ := lcWakeRouteDrainSetup(t, "drain-v1")
		req := f.requestFor(task)
		frozen := f.freeze(task, 2)
		f.setTaskError(task, "drain-v2")

		// 任务更新让旧版本失效；冻结中不能先清掉原认领行，也不能重投。
		f.restart()
		f.advance(time.Minute)
		f.sweepOK()
		lcWakeDrainExpectBlocked(t, f, task, frozen.Generation, req, 0)

		f.process(req)
		f.restart()
		f.advance(time.Minute)
		f.sweepOK()
		if claim, ok := f.claimFor(task, req); !ok || claim.state != ProjectCutoverClaimResolved {
			t.Fatalf("stale task drain claim = %+v ok=%t", claim, ok)
		}
		if st := lcWakeDrainState(t, f, task); st.UnresolvedClaims != 0 {
			t.Fatalf("stale task unresolved = %d", st.UnresolvedClaims)
		}
		if len(f.extern) != 0 || len(f.messages()) != 1 || f.agent.calls.Load() != 1 {
			t.Fatalf("frozen stale drain delivered: extern=%d msgs=%d calls=%d",
				len(f.extern), len(f.messages()), f.agent.calls.Load())
		}
		// 新版本在冻结中只登记不投递；回退后只投递新版本，旧请求不重放。
		f.advance(time.Minute)
		f.sweepOK()
		if len(f.extern) != 0 || len(f.messages()) != 1 || f.agent.calls.Load() != 1 {
			t.Fatalf("frozen new version delivered: extern=%d msgs=%d calls=%d",
				len(f.extern), len(f.messages()), f.agent.calls.Load())
		}
		st := f.rollbackLegacy(task, frozen.Generation)
		if st.Owner != ProjectCutoverSideLegacy {
			t.Fatalf("rollback = %+v", st)
		}
		f.advance(time.Minute)
		f.sweepOK()
		if len(f.extern) != 1 || f.extern[0].RequestID == req {
			t.Fatalf("rollback new version batches = %+v", f.extern)
		}
		if len(f.messages()) != 1 || f.agent.calls.Load() != 1 {
			t.Fatalf("old request replayed to project: msgs=%d calls=%d",
				len(f.messages()), f.agent.calls.Load())
		}
	})

	t.Run("archived_task_preserves_claim_until_processed", func(t *testing.T) {
		f, task, _ := lcWakeRouteDrainSetup(t, "drain-archive")
		req := f.requestFor(task)
		frozen := f.freeze(task, 2)
		if _, err := f.e.store.db.ExecContext(f.ctx,
			`UPDATE tasks SET archived_at=? WHERE root_id=? AND id=?`,
			formatProjectWaitTime(f.now), f.root, task); err != nil {
			t.Fatalf("archive task: %v", err)
		}
		f.restart()
		f.advance(time.Minute)
		f.sweepOK()
		lcWakeDrainExpectBlocked(t, f, task, frozen.Generation, req, 0)

		f.process(req)
		f.restart()
		f.advance(time.Minute)
		f.sweepOK()
		if claim, ok := f.claimFor(task, req); !ok || claim.state != ProjectCutoverClaimResolved {
			t.Fatalf("archived drain claim = %+v ok=%t", claim, ok)
		}
		if st := lcWakeDrainState(t, f, task); st.UnresolvedClaims != 0 {
			t.Fatalf("archived unresolved = %d", st.UnresolvedClaims)
		}
		if len(f.extern) != 0 || len(f.messages()) != 1 || f.agent.calls.Load() != 1 {
			t.Fatalf("archived drain delivered: extern=%d msgs=%d calls=%d",
				len(f.extern), len(f.messages()), f.agent.calls.Load())
		}
		if st := f.rollbackLegacy(task, frozen.Generation); st.Owner != ProjectCutoverSideLegacy {
			t.Fatalf("archived rollback = %+v", st)
		}
	})
}
