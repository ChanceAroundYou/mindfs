package kanban

import (
	"testing"
	"time"
)

// Join the startup live-session recheck and the project wake consumer on
// one reopened ledger. No driver or reliable result survives this restart.
func TestProjectWakeAfterRecoveredSessionDisappears(t *testing.T) {
	f, id := lcWakeResumableProject(t)
	ctx, store := f.ctx, f.e.store
	run := &Runflow{ID: "run-" + id, TaskID: id, Revision: 1, Graph: wfDef(wfNode("work", NodeKindAgent))}
	must(t, store.CreateRunflowAndSetEngine(ctx, run), "run")
	must(t, store.UpdateTaskStatus(ctx, id, StatusRunning, false), "busy")
	n := startWorkflowAgentNode(t, store, run.ID, "work", "isolated-worker")
	f.sweepOK()
	f.restart()
	store = f.e.store
	active := true
	f.svc.SetSessionRunningProbe(func(s string) bool { return active && s == n.SessionKey })
	_, err := f.svc.recoverRunflowsOnStartup(ctx, f.root, store, nil)
	must(t, err, "startup")
	must(t, f.svc.recheckLiveExecutions(ctx, f.root, store), "still running")
	active = false
	for range 2 {
		must(t, f.svc.recheckLiveExecutions(ctx, f.root, store), "late loss")
	}
	row, err := store.RunflowNodeByID(ctx, n.ID)
	if err != nil || row.Status != RunflowNodePending || row.ExecutionGen != n.ExecutionGen || row.SessionKey != n.SessionKey {
		t.Fatalf("unexpected recheck %+v %v", row, err)
	}
	f.advance(time.Minute)
	f.sweepOK()
	req := f.requestFor(id)
	if req == "" {
		t.Fatalf("no owner wake on parked execution: %+v", f.messages())
	}
	f.process(req)
	f.restart()
	for range 3 {
		f.advance(time.Minute)
		f.sweepOK()
	}
	if f.agent.calls.Load() != 1 || len(f.wakes(id)) != 1 {
		t.Fatalf("calls=%d wakes=%+v", f.agent.calls.Load(), f.wakes(id))
	}
}
