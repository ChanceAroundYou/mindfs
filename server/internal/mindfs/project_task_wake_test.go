package mindfs

import (
	"testing"
	"time"
)

func TestProjectTaskWakeRecovery(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	detail, err := f.svc.CreateProjectTask(f.ctx, CreateTaskInput{RootID: f.root, Name: "project task", Input: "work"})
	if err != nil {
		t.Fatal(err)
	}
	id := detail.Task.ID
	f.bindTask(id, 1)
	gen := lcControlToProject(t, f, id)
	if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, id, gen, "operator", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.recoverProjectTaskWake(f.ctx, f.e.store, "account", f.now); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.recoverProjectTaskWake(f.ctx, f.e.store, "account", f.now); err != nil {
		t.Fatal(err)
	}
	rows, err := f.e.store.taskWakeRows(f.ctx, "account")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, r := range rows {
		if r.TaskID == id && r.project != nil {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("project subscriptions = %d", count)
	}
	f.restart()
	if err := f.svc.recoverProjectTaskWake(f.ctx, f.e.store, "account", f.now); err != nil {
		t.Fatal(err)
	}
	rows, err = f.e.store.taskWakeRows(f.ctx, "account")
	if err != nil {
		t.Fatal(err)
	}
	count = 0
	for _, r := range rows {
		if r.TaskID == id && r.project != nil {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("subscriptions after restart = %d", count)
	}
	f.setTaskError(id, "project wake failure")
	f.sweepOK()
	req := f.requestFor(id)
	if req == "" || len(f.messages()) != 1 {
		t.Fatalf("missing project delivery: request=%q messages=%d", req, len(f.messages()))
	}
	f.sweepOK()
	if len(f.messages()) != 1 {
		t.Fatalf("duplicate project delivery: %d", len(f.messages()))
	}
	f.process(req)
	f.advance(time.Minute)
	f.sweepOK()
	if claim, ok := f.claimFor(id, req); !ok || claim.state != ProjectCutoverClaimResolved {
		t.Fatalf("claim not settled: %+v", claim)
	}

}

// Approval can be created and executed entirely between two sweeps.
func TestProjectAcceptanceWakeWithoutPendingSweep(t *testing.T) {
	f := newLCCloseout(t)
	fact := func(gen int64) string {
		t.Helper()
		r := taskWakeRow{TaskWakeEvent: TaskWakeEvent{TaskID: f.tasks["task-a"]}, project: &projectTaskWakeTarget{Generation: gen}}
		version, closed, err := f.svc.taskWakeFact(t.Context(), f.store, &r, time.Now())
		if err != nil || closed || r.Reason != "review" || version == "" {
			t.Fatalf("fact=%q reason=%q closed=%v err=%v", version, r.Reason, closed, err)
		}
		return version
	}
	before := fact(2)
	a := f.request(t, "record_acceptance", lcEvidence("result.txt"), true)
	f.approve(t, a)
	after := fact(2)
	if after == before || after != fact(2) || before != fact(3) {
		t.Fatalf("acceptance should change only the current generation once: %s -> %s", before, after)
	}
}

func TestNativeProjectWakeFrozenReceiptAfterRestart(t *testing.T) {
	f, id := lcWakeResumableProject(t)
	f.setTaskError(id, "frozen while being processed")
	f.sweepOK()
	request := f.requestFor(id)
	rows := lcWakeProjectRows(t, f, id)
	if len(rows) != 1 || request == "" || rows[0].request != request {
		t.Fatalf("missing native wake: %+v", rows)
	}
	frozen := f.freeze(id, rows[0].project.Generation)
	f.advance(time.Minute)
	f.sweepOK()
	lcWakeDrainExpectBlocked(t, f, id, frozen.Generation, request, 0)
	f.process(request)
	f.restart()
	for _, change := range []func(*projectTaskWakeTarget){
		func(p *projectTaskWakeTarget) { p.Generation++ },
		func(p *projectTaskWakeTarget) { p.Revision++ },
		func(p *projectTaskWakeTarget) { p.ProjectID += "-other" },
	} {
		row := rows[0]
		target := *row.project
		change(&target)
		row.project = &target
		if handled, err := f.svc.drainFrozenTaskWake(f.ctx, f.e.store, &row, f.now); err != nil || handled {
			t.Fatalf("mismatched subscription settled: %+v handled=%t err=%v", target, handled, err)
		}
		lcWakeDrainExpectBlocked(t, f, id, frozen.Generation, request, 1)
	}
	f.advance(time.Minute)
	f.sweepOK()
	if state := lcWakeDrainState(t, f, id); state.UnresolvedClaims != 0 {
		t.Fatalf("processed native wake blocks rollback: %+v", state)
	}
	if wakes := f.wakes(id); len(wakes) != 1 || wakes[0].status != "done" || wakes[0].request != request {
		t.Fatalf("original wake not settled: %+v", wakes)
	}
	if active := lcWakeProjectRows(t, f, id); len(active) != 0 {
		t.Fatalf("rearmed frozen subscription: %+v", active)
	}
	f.rollbackLegacy(id, frozen.Generation)
	f.sweepOK()
	if f.agent.calls.Load() != 1 || len(f.messages()) != 1 || len(f.extern) != 0 {
		t.Fatal("settlement replayed the original event")
	}
}
