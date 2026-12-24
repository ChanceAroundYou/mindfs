package kanban

import (
	"context"
	"testing"

	"mindfs/server/internal/fs"
)

// lcWaitSetRestart 验证全部条件满足跨真实重新打开设备库累计，等待记录、已见位置、
// 后续目标和待投递唤醒引用都持久化；重启后不会重放或丢失，且唤醒仍可认领。
func lcWaitSetRestart(t *testing.T) {
	ctx := context.Background()
	clock := newLCWaitSetClock()
	tmp := t.TempDir()
	dir := tmp + "/db-restart"
	root := fs.NewRootInfo("root-a", "root-a", tmp+"/root-a")
	first := lcOpenOwnershipStore(t, dir, root)
	first.now = clock.Now
	ws1 := first.WaitSet()
	reg := lcWaitSetExternalRegistration("wait-restart-all", "all",
		lcWaitSetExternalCond("cond-a", "job-a"),
		lcWaitSetExternalCond("cond-b", "job-b"))
	wait, created, err := ws1.RegisterWait(ctx, reg)
	if err != nil || !created || wait.Status != ProjectWaitStatusWaiting {
		t.Fatalf("RegisterWait = %+v created=%v err=%v", wait, created, err)
	}
	partial, applied, err := ws1.ObserveSource(ctx, wait.WaitID, "cond-a",
		lcWaitSetExternalObs("job-a", "va1", ProjectWaitObservationSatisfied))
	if err != nil || !applied || partial.Status != ProjectWaitStatusWaiting {
		t.Fatalf("pre-restart partial = %+v applied=%v err=%v", partial, applied, err)
	}
	if _, applied, err := ws1.ObserveSource(ctx, wait.WaitID, "cond-a",
		lcWaitSetExternalObs("job-a", "va1", ProjectWaitObservationSatisfied)); err != nil || applied {
		t.Fatalf("pre-restart duplicate applied=%v err=%v, want false/nil", applied, err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first store: %v", err)
	}

	second := lcOpenOwnershipStore(t, dir, root)
	second.now = clock.Now
	persisted, err := second.ProjectWait().GetWait(ctx, wait.WaitID)
	if err != nil || persisted.Status != ProjectWaitStatusWaiting || persisted.Paused ||
		persisted.OwnerRef != "owner:main-session" || persisted.RunID != "run-7" ||
		string(persisted.Target) != string(lcWaitSetTarget("next-step")) ||
		len(persisted.Conditions) != 2 ||
		persisted.Conditions[0].Status != ProjectWaitConditionSatisfied ||
		persisted.Conditions[0].SeenVersion != "va1" ||
		persisted.Conditions[1].Status != ProjectWaitConditionPending {
		t.Fatalf("persisted wait after restart = %+v err=%v", persisted, err)
	}
	if got := lcWaitSetSignalCount(t, second, wait.WaitID); got != 1 {
		t.Fatalf("signals after restart = %d, want 1 deduped signal", got)
	}
	if wakeups, err := second.ProjectWait().ListWakeupsByWait(ctx, wait.WaitID); err != nil || len(wakeups) != 0 {
		t.Fatalf("wakeups before second condition = %+v err=%v, want none", wakeups, err)
	}
	ws2 := second.WaitSet()
	if _, applied, err := ws2.ObserveSource(ctx, wait.WaitID, "cond-a",
		lcWaitSetExternalObs("job-a", "va1", ProjectWaitObservationSatisfied)); err != nil || applied {
		t.Fatalf("post-restart duplicate applied=%v err=%v, want false/nil", applied, err)
	}
	complete, applied, err := ws2.ObserveSource(ctx, wait.WaitID, "cond-b",
		lcWaitSetExternalObs("job-b", "vb2", ProjectWaitObservationSatisfied))
	if err != nil || !applied || complete.Status != ProjectWaitStatusSatisfied ||
		complete.TriggerSourceID != "job-b" || complete.TriggerChangeVersion != "vb2" ||
		string(complete.Target) != string(lcWaitSetTarget("next-step")) {
		t.Fatalf("post-restart completion = %+v applied=%v err=%v", complete, applied, err)
	}
	if wakeups, err := second.ProjectWait().ListWakeupsByWait(ctx, wait.WaitID); err != nil ||
		len(wakeups) != 1 || wakeups[0].Status != ProjectWaitWakeupPending {
		t.Fatalf("wakeups after restart completion = %+v err=%v", wakeups, err)
	}
	list, err := second.ProjectWait().ListWaits(ctx, ProjectWaitListFilter{
		RootID: "root-a", SessionKey: "session-waiter", OwnerRef: "owner:main-session",
		Status: ProjectWaitStatusSatisfied,
	})
	if err != nil || len(list) != 1 || list[0].WaitID != wait.WaitID {
		t.Fatalf("ListWaits after restart = %+v err=%v", list, err)
	}
	if again, createdAgain, err := ws2.RegisterWait(ctx, reg); err != nil || createdAgain ||
		again.Status != ProjectWaitStatusSatisfied {
		t.Fatalf("re-register existing wait = %+v created=%v err=%v", again, createdAgain, err)
	}
	if err := second.Close(); err != nil {
		t.Fatalf("close second store: %v", err)
	}

	third := lcOpenOwnershipStore(t, dir, root)
	third.now = clock.Now
	wakeups, err := third.ProjectWait().ListWakeupsByWait(ctx, wait.WaitID)
	if err != nil || len(wakeups) != 1 {
		t.Fatalf("wakeups after second restart = %+v err=%v", wakeups, err)
	}
	claimed, err := third.ProjectWait().ClaimWakeup(ctx, wakeups[0].WakeupID, "worker-after-restart")
	if err != nil || !claimed {
		t.Fatalf("ClaimWakeup after restart = %v err=%v", claimed, err)
	}
	got, err := third.ProjectWait().GetWakeup(ctx, wakeups[0].WakeupID)
	if err != nil || got.Status != ProjectWaitWakeupClaimed || got.ClaimedBy != "worker-after-restart" ||
		got.Attempts != 0 || got.WaitID != wait.WaitID {
		t.Fatalf("claimed wakeup after restart = %+v err=%v", got, err)
	}
}
