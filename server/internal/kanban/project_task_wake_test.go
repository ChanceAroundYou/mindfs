package kanban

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
