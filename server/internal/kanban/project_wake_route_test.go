package kanban

import (
	"strings"
	"testing"
	"time"
)

func TestLCProjectWakeRoute(t *testing.T) {
	t.Run("external_frozen_project_rollback", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		task := lcCutoverTaskID

		f.setTaskError(task, "route-legacy")
		f.sweepOK()
		if len(f.extern) != 1 || len(f.extern[0].Events) != 1 ||
			f.extern[0].Events[0].TaskID != task {
			t.Fatalf("legacy receiver batches = %+v", f.extern)
		}
		legacyReq := f.extern[0].RequestID
		if legacyReq == "" {
			t.Fatal("legacy request id missing")
		}
		claim, ok := f.claimFor(task, legacyReq)
		if !ok || claim.side != ProjectCutoverSideLegacy ||
			claim.state != ProjectCutoverClaimResolved || claim.gen != 0 {
			t.Fatalf("legacy claim = %+v ok=%t", claim, ok)
		}
		if f.agent.calls.Load() != 0 || len(f.messages()) != 0 {
			t.Fatalf("legacy wake reached project: calls=%d msgs=%d",
				f.agent.calls.Load(), len(f.messages()))
		}

		st := f.freeze(task, 0)
		if st.Phase != ProjectCutoverPhaseFrozen || st.Generation != 1 {
			t.Fatalf("freeze state = %+v", st)
		}
		f.setTaskError(task, "route-frozen")
		f.sweepOK()
		if len(f.extern) != 1 || f.agent.calls.Load() != 0 || len(f.messages()) != 0 {
			t.Fatalf("frozen wake escaped: extern=%d calls=%d msgs=%d",
				len(f.extern), f.agent.calls.Load(), len(f.messages()))
		}
		if wakes := f.wakes(task); len(wakes) == 0 || wakes[len(wakes)-1].status != "pending" {
			t.Fatalf("frozen wake not pending: %+v", wakes)
		}

		st = f.switchProject(task, st.Generation)
		if st.Phase != ProjectCutoverPhaseActive ||
			st.Owner != ProjectCutoverSideProject || st.Generation != 2 {
			t.Fatalf("switch state = %+v", st)
		}
		f.sweepOK()
		if len(f.extern) != 1 {
			t.Fatalf("project wake fell back to legacy: %+v", f.extern)
		}
		projReq := f.requestFor(task)
		if projReq == "" || projReq == legacyReq {
			t.Fatalf("project request = %q legacy=%q", projReq, legacyReq)
		}
		if r := f.receipt(projReq); r.State != ProjectInboxReceived {
			t.Fatalf("project receipt = %+v", r)
		}
		if f.agent.calls.Load() != 0 || len(f.messages()) != 1 {
			t.Fatalf("received should not process: calls=%d msgs=%d",
				f.agent.calls.Load(), len(f.messages()))
		}
		claim, ok = f.claimFor(task, projReq)
		if !ok || claim.side != ProjectCutoverSideProject ||
			claim.state != ProjectCutoverClaimClaimed || claim.gen != 2 {
			t.Fatalf("project claim = %+v ok=%t", claim, ok)
		}

		f.advance(time.Minute)
		f.sweepOK()
		if f.requestFor(task) != projReq || len(f.messages()) != 1 || f.agent.calls.Load() != 0 {
			t.Fatalf("received replay changed delivery: req=%q msgs=%d calls=%d",
				f.requestFor(task), len(f.messages()), f.agent.calls.Load())
		}
		if r := f.receipt(projReq); r.State != ProjectInboxReceived {
			t.Fatalf("replay receipt = %+v", r)
		}

		f.process(projReq)
		if f.agent.calls.Load() != 1 {
			t.Fatalf("project model calls = %d, want 1", f.agent.calls.Load())
		}
		f.advance(time.Minute)
		f.sweepOK()
		claim, ok = f.claimFor(task, projReq)
		if !ok || claim.state != ProjectCutoverClaimResolved || claim.gen != 2 {
			t.Fatalf("processed claim = %+v ok=%t", claim, ok)
		}
		if wakes := f.wakes(task); len(wakes) == 0 || wakes[len(wakes)-1].status != "done" {
			t.Fatalf("project wake not done: %+v", wakes)
		}
		if len(f.extern) != 1 || f.agent.calls.Load() != 1 || len(f.messages()) != 1 {
			t.Fatalf("counts changed after project process: extern=%d calls=%d msgs=%d",
				len(f.extern), f.agent.calls.Load(), len(f.messages()))
		}

		st = f.freeze(task, 2)
		if st.Phase != ProjectCutoverPhaseFrozen || st.Generation != 3 {
			t.Fatalf("second freeze state = %+v", st)
		}
		f.setTaskError(task, "route-rollback")
		f.sweepOK()
		if len(f.extern) != 1 || f.agent.calls.Load() != 1 || len(f.messages()) != 1 {
			t.Fatalf("frozen rollback event escaped: extern=%d calls=%d msgs=%d",
				len(f.extern), f.agent.calls.Load(), len(f.messages()))
		}
		st = f.rollbackLegacy(task, st.Generation)
		if st.Phase != ProjectCutoverPhaseActive ||
			st.Owner != ProjectCutoverSideLegacy || st.Generation != 4 {
			t.Fatalf("rollback state = %+v", st)
		}
		f.sweepOK()
		if len(f.extern) != 2 || len(f.extern[1].Events) != 1 ||
			f.extern[1].Events[0].TaskID != task {
			t.Fatalf("rollback receiver batches = %+v", f.extern)
		}
		rollbackReq := f.extern[1].RequestID
		if rollbackReq == "" || rollbackReq == projReq {
			t.Fatalf("rollback request = %q project=%q", rollbackReq, projReq)
		}
		claim, ok = f.claimFor(task, rollbackReq)
		if !ok || claim.side != ProjectCutoverSideLegacy ||
			claim.state != ProjectCutoverClaimResolved || claim.gen != 4 {
			t.Fatalf("rollback claim = %+v ok=%t", claim, ok)
		}
		if f.agent.calls.Load() != 1 || len(f.messages()) != 1 {
			t.Fatalf("rollback wake reached project: calls=%d msgs=%d",
				f.agent.calls.Load(), len(f.messages()))
		}
	})

	t.Run("restart_preserves_pending_receipt", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		task := lcCutoverTaskID
		st := f.freeze(task, 0)
		st = f.switchProject(task, st.Generation)
		if st.Owner != ProjectCutoverSideProject {
			t.Fatalf("switch = %+v", st)
		}
		f.setTaskError(task, "restart-pending")
		f.sweepOK()
		req := f.requestFor(task)
		if req == "" || f.receipt(req).State != ProjectInboxReceived {
			t.Fatalf("request=%q receipt=%+v", req, f.receipt(req))
		}
		if len(f.extern) != 0 || len(f.messages()) != 1 || f.agent.calls.Load() != 0 {
			t.Fatalf("before restart extern=%d msgs=%d calls=%d",
				len(f.extern), len(f.messages()), f.agent.calls.Load())
		}

		f.restart()
		if f.requestFor(task) != req {
			t.Fatalf("request changed across restart: %q -> %q", req, f.requestFor(task))
		}
		if r := f.receipt(req); r.State != ProjectInboxReceived {
			t.Fatalf("receipt across restart = %+v", r)
		}
		f.advance(time.Minute)
		f.sweepOK()
		if len(f.extern) != 0 || len(f.messages()) != 1 || f.agent.calls.Load() != 0 {
			t.Fatalf("after restart replay extern=%d msgs=%d calls=%d",
				len(f.extern), len(f.messages()), f.agent.calls.Load())
		}

		f.process(req)
		if f.agent.calls.Load() != 1 {
			t.Fatalf("model calls after restart = %d, want 1", f.agent.calls.Load())
		}
		f.advance(time.Minute)
		f.sweepOK()
		claim, ok := f.claimFor(task, req)
		if !ok || claim.state != ProjectCutoverClaimResolved ||
			claim.side != ProjectCutoverSideProject {
			t.Fatalf("claim after restart = %+v ok=%t", claim, ok)
		}
		if len(f.extern) != 0 || len(f.messages()) != 1 {
			t.Fatalf("final counts extern=%d msgs=%d", len(f.extern), len(f.messages()))
		}
	})

	t.Run("mixed_batch_isolated_by_target", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		const projectTask = "task-p"
		f.createTask(projectTask)
		f.bindTask(projectTask, 1)
		st := f.freeze(projectTask, 0)
		st = f.switchProject(projectTask, st.Generation)
		if st.Owner != ProjectCutoverSideProject {
			t.Fatalf("switch project task = %+v", st)
		}
		f.setTaskError(lcCutoverTaskID, "mixed-legacy")
		f.setTaskError(projectTask, "mixed-project")
		f.sweepOK()

		if len(f.extern) != 1 || len(f.extern[0].Events) != 1 ||
			f.extern[0].Events[0].TaskID != lcCutoverTaskID {
			t.Fatalf("legacy mixed batch = %+v", f.extern)
		}
		for _, ev := range f.extern[0].Events {
			if ev.TaskID == projectTask {
				t.Fatalf("project event leaked into legacy batch: %+v", f.extern[0])
			}
		}
		msgs := f.messages()
		if len(msgs) != 1 || !strings.Contains(msgs[0].Body, "task_id="+projectTask) ||
			strings.Contains(msgs[0].Body, "task_id="+lcCutoverTaskID) {
			t.Fatalf("project mixed messages = %+v", msgs)
		}
		projReq := f.requestFor(projectTask)
		if projReq == "" || projReq == f.extern[0].RequestID {
			t.Fatalf("mixed requests legacy=%q project=%q", f.extern[0].RequestID, projReq)
		}
		if f.agent.calls.Load() != 0 {
			t.Fatalf("project event processed before serve: %d", f.agent.calls.Load())
		}
		f.process(projReq)
		if f.agent.calls.Load() != 1 {
			t.Fatalf("project receiver calls = %d, want 1", f.agent.calls.Load())
		}
		f.advance(time.Minute)
		f.sweepOK()
		if len(f.extern) != 1 || len(f.messages()) != 1 {
			t.Fatalf("mixed counts extern=%d msgs=%d", len(f.extern), len(f.messages()))
		}
		projClaim, ok := f.claimFor(projectTask, projReq)
		if !ok || projClaim.state != ProjectCutoverClaimResolved ||
			projClaim.side != ProjectCutoverSideProject {
			t.Fatalf("project mixed claim = %+v ok=%t", projClaim, ok)
		}
		legacyClaim, ok := f.claimFor(lcCutoverTaskID, f.extern[0].RequestID)
		if !ok || legacyClaim.state != ProjectCutoverClaimResolved ||
			legacyClaim.side != ProjectCutoverSideLegacy {
			t.Fatalf("legacy mixed claim = %+v ok=%t", legacyClaim, ok)
		}
	})

	t.Run("lost_binding_holds_pending", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		task := lcCutoverTaskID
		st := f.freeze(task, 0)
		st = f.switchProject(task, st.Generation)
		if st.Owner != ProjectCutoverSideProject {
			t.Fatalf("switch = %+v", st)
		}
		_, err := f.e.store.db.ExecContext(f.ctx,
			`DELETE FROM project_contexts WHERE root_id = ? AND task_id = ?`, f.root, task)
		if err != nil {
			t.Fatalf("delete task binding: %v", err)
		}
		f.setTaskError(task, "lost-binding")
		f.sweepOK()
		if len(f.extern) != 0 || len(f.messages()) != 0 || f.agent.calls.Load() != 0 {
			t.Fatalf("lost binding delivered: extern=%d msgs=%d calls=%d",
				len(f.extern), len(f.messages()), f.agent.calls.Load())
		}
		if wakes := f.wakes(task); len(wakes) == 0 || wakes[len(wakes)-1].status != "pending" {
			t.Fatalf("lost binding wake = %+v", wakes)
		}
	})
	t.Run("same_batch_partial_receipt_settles_frozen_task", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		const projectTask = "task-p"
		f.createTask(projectTask)
		f.bindTask(projectTask, 1)
		st := f.freeze(lcCutoverTaskID, 0)
		st = f.switchProject(lcCutoverTaskID, st.Generation)
		if st.Owner != ProjectCutoverSideProject || st.Generation != 2 {
			t.Fatalf("switch first task = %+v", st)
		}
		st = f.freeze(projectTask, 0)
		st = f.switchProject(projectTask, st.Generation)
		if st.Owner != ProjectCutoverSideProject || st.Generation != 2 {
			t.Fatalf("switch second task = %+v", st)
		}
		f.setTaskError(lcCutoverTaskID, "same-batch-a")
		f.setTaskError(projectTask, "same-batch-b")
		f.sweepOK()

		req := f.requestFor(lcCutoverTaskID)
		if req == "" || f.requestFor(projectTask) != req {
			t.Fatalf("same batch requests = %q / %q", req, f.requestFor(projectTask))
		}
		msgs := f.messages()
		if len(msgs) != 1 || !strings.Contains(msgs[0].Body, "task_id="+lcCutoverTaskID) ||
			!strings.Contains(msgs[0].Body, "task_id="+projectTask) {
			t.Fatalf("same batch messages = %+v", msgs)
		}
		for _, id := range []string{lcCutoverTaskID, projectTask} {
			claim, ok := f.claimFor(id, req)
			if !ok || claim.side != ProjectCutoverSideProject ||
				claim.state != ProjectCutoverClaimClaimed || claim.gen != 2 {
				t.Fatalf("same batch claim %s = %+v ok=%t", id, claim, ok)
			}
		}
		if len(f.extern) != 0 || f.agent.calls.Load() != 0 {
			t.Fatalf("same batch before process extern=%d calls=%d",
				len(f.extern), f.agent.calls.Load())
		}

		// 同一批请求里只冻结第一个任务；原请求处理后，两个任务都要结清且不重投。
		frozen := f.freeze(lcCutoverTaskID, 2)
		if frozen.Phase != ProjectCutoverPhaseFrozen || frozen.Generation != 3 ||
			frozen.UnresolvedClaims != 1 {
			t.Fatalf("partial freeze = %+v", frozen)
		}
		f.process(req)
		f.restart()
		f.advance(time.Minute)
		f.sweepOK()
		for _, id := range []string{lcCutoverTaskID, projectTask} {
			claim, ok := f.claimFor(id, req)
			if !ok || claim.side != ProjectCutoverSideProject ||
				claim.state != ProjectCutoverClaimResolved || claim.gen != 2 {
				t.Fatalf("same batch resolved claim %s = %+v ok=%t", id, claim, ok)
			}
		}
		if st := lcWakeDrainState(t, f, lcCutoverTaskID); st.UnresolvedClaims != 0 {
			t.Fatalf("same batch unresolved claims = %d", st.UnresolvedClaims)
		}
		for _, id := range []string{lcCutoverTaskID, projectTask} {
			wakes := f.wakes(id)
			if len(wakes) != 1 || wakes[0].status != "done" || wakes[0].request != req {
				t.Fatalf("same batch wakes %s = %+v", id, wakes)
			}
		}
		if len(f.extern) != 0 || len(f.messages()) != 1 || f.agent.calls.Load() != 1 {
			t.Fatalf("same batch replay extern=%d msgs=%d calls=%d",
				len(f.extern), len(f.messages()), f.agent.calls.Load())
		}
		if st := f.rollbackLegacy(lcCutoverTaskID, frozen.Generation); st.Owner != ProjectCutoverSideLegacy {
			t.Fatalf("same batch rollback = %+v", st)
		}
		f.advance(time.Minute)
		f.sweepOK()
		if len(f.extern) != 0 || len(f.messages()) != 1 || f.agent.calls.Load() != 1 {
			t.Fatalf("same batch rollback delivery extern=%d msgs=%d calls=%d",
				len(f.extern), len(f.messages()), f.agent.calls.Load())
		}
	})

	t.Run("unbound_tasks_keep_legacy_merging", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		const first, second = "task-unbound-a", "task-unbound-b"
		f.createTask(first)
		f.createTask(second)
		f.setTaskError(lcCutoverTaskID, "merge-legacy-bound")
		f.setTaskError(first, "merge-unbound-a")
		f.setTaskError(second, "merge-unbound-b")
		f.sweepOK()

		if len(f.extern) != 1 || len(f.extern[0].Events) != 3 ||
			f.extern[0].SessionKey != "chat" {
			t.Fatalf("unbound merged batch = %+v", f.extern)
		}
		seen := map[string]bool{}
		for _, ev := range f.extern[0].Events {
			seen[ev.TaskID] = true
		}
		for _, id := range []string{lcCutoverTaskID, first, second} {
			if !seen[id] {
				t.Fatalf("unbound merged batch missing %s: %+v", id, f.extern[0].Events)
			}
		}
		if len(f.messages()) != 0 || f.agent.calls.Load() != 0 {
			t.Fatalf("unbound merged batch reached project: msgs=%d calls=%d",
				len(f.messages()), f.agent.calls.Load())
		}
		f.restart()
		f.advance(time.Minute)
		f.sweepOK()
		if len(f.extern) != 1 || len(f.messages()) != 0 || f.agent.calls.Load() != 0 {
			t.Fatalf("unbound merged replay extern=%d msgs=%d calls=%d",
				len(f.extern), len(f.messages()), f.agent.calls.Load())
		}
	})

}
