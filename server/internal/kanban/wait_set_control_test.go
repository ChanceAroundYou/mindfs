package kanban

import (
	"context"
	"testing"
	"time"
)

func lcWaitSetPauseAndResume(t *testing.T) {
	ctx := context.Background()
	clock := newLCWaitSetClock()
	_, receiver := lcOpenMessagePair(t)
	receiver.now = clock.Now
	ws := receiver.WaitSet()
	wait, _, err := ws.RegisterWait(ctx, lcWaitSetExternalRegistration("wait-paused", "any",
		lcWaitSetExternalCond("cond-a", "job-a"),
		lcWaitSetExternalCond("cond-b", "job-b")))
	if err != nil || wait.Status != ProjectWaitStatusWaiting {
		t.Fatalf("register wait = %+v err=%v", wait, err)
	}
	paused, changed, err := receiver.ProjectWait().PauseWait(ctx, wait.WaitID)
	if err != nil || !changed || !paused.Paused {
		t.Fatalf("PauseWait = %+v changed=%v err=%v", paused, changed, err)
	}
	again, changed, err := receiver.ProjectWait().PauseWait(ctx, wait.WaitID)
	if err != nil || changed || !again.Paused {
		t.Fatalf("second PauseWait = %+v changed=%v err=%v, want idempotent", again, changed, err)
	}
	hit, applied, err := ws.ObserveSource(ctx, wait.WaitID, "cond-a",
		lcWaitSetExternalObs("job-a", "va1", ProjectWaitObservationSatisfied))
	if err != nil || !applied || hit.Status != ProjectWaitStatusWaiting || !hit.Paused {
		t.Fatalf("satisfied while paused = %+v applied=%v err=%v, want waiting+paused", hit, applied, err)
	}
	if hit.Conditions[0].Status != ProjectWaitConditionSatisfied || hit.Conditions[0].SeenVersion != "va1" {
		t.Fatalf("paused hit did not record condition and seen position: %+v", hit.Conditions)
	}
	if wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, wait.WaitID); err != nil || len(wakeups) != 0 {
		t.Fatalf("wakeups while paused satisfied = %+v err=%v, want none", wakeups, err)
	}
	exc, applied, err := ws.ObserveSource(ctx, wait.WaitID, "cond-b",
		lcWaitSetExternalObs("job-b", "vb2", ProjectWaitObservationException))
	if err != nil || !applied || exc.Status != ProjectWaitStatusWaiting || !exc.Paused {
		t.Fatalf("exception while paused = %+v applied=%v err=%v, want still waiting+paused", exc, applied, err)
	}
	if wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, wait.WaitID); err != nil || len(wakeups) != 0 {
		t.Fatalf("wakeups while paused exception = %+v err=%v, want none", wakeups, err)
	}
	resumed, changed, err := receiver.ProjectWait().ResumeWait(ctx, wait.WaitID)
	if err != nil || !changed || resumed.Paused || resumed.Status != ProjectWaitStatusException ||
		resumed.TriggerSourceID != "job-b" || resumed.TriggerChangeVersion != "vb2" {
		t.Fatalf("ResumeWait = %+v changed=%v err=%v, want exception from recorded hit", resumed, changed, err)
	}
	wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, wait.WaitID)
	if err != nil || len(wakeups) != 1 || wakeups[0].Outcome != ProjectWaitStatusException {
		t.Fatalf("wakeups after resume = %+v err=%v, want one exception", wakeups, err)
	}
	if _, changed, err := receiver.ProjectWait().ResumeWait(ctx, wait.WaitID); err != nil || changed {
		t.Fatalf("second ResumeWait changed=%v err=%v, want no-op", changed, err)
	}

	// 暂停期间没有命中时恢复仍 waiting；之后的命中正常结算。
	idle, _, err := ws.RegisterWait(ctx, lcWaitSetExternalRegistration("wait-paused-idle", "any",
		lcWaitSetExternalCond("cond-a", "job-idle")))
	if err != nil {
		t.Fatalf("register idle wait: %v", err)
	}
	if _, changed, err := receiver.ProjectWait().PauseWait(ctx, idle.WaitID); err != nil || !changed {
		t.Fatalf("pause idle changed=%v err=%v", changed, err)
	}
	idle, changed, err = receiver.ProjectWait().ResumeWait(ctx, idle.WaitID)
	if err != nil || !changed || idle.Paused || idle.Status != ProjectWaitStatusWaiting {
		t.Fatalf("resume idle = %+v changed=%v err=%v, want waiting unpaused", idle, changed, err)
	}
	if wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, idle.WaitID); err != nil || len(wakeups) != 0 {
		t.Fatalf("idle wakeups = %+v err=%v, want none", wakeups, err)
	}

	// 登记时就带暂停：命中先记录，显式 Resume 才结算并写唤醒引用。
	initialReg := lcWaitSetExternalRegistration("wait-initially-paused", "any",
		lcWaitSetExternalCond("cond-a", "job-init-paused"))
	initialReg.Paused = true
	initial, _, err := ws.RegisterWait(ctx, initialReg)
	if err != nil || !initial.Paused || initial.Status != ProjectWaitStatusWaiting {
		t.Fatalf("register initially paused = %+v err=%v", initial, err)
	}
	if hit, applied, err := ws.ObserveSource(ctx, initial.WaitID, "cond-a",
		lcWaitSetExternalObs("job-init-paused", "v-init", ProjectWaitObservationSatisfied)); err != nil ||
		!applied || hit.Status != ProjectWaitStatusWaiting || !hit.Paused {
		t.Fatalf("hit on initially paused = %+v applied=%v err=%v", hit, applied, err)
	}
	if wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, initial.WaitID); err != nil || len(wakeups) != 0 {
		t.Fatalf("initially paused wakeups = %+v err=%v, want none", wakeups, err)
	}
	resumedInitial, changed, err := receiver.ProjectWait().ResumeWait(ctx, initial.WaitID)
	if err != nil || !changed || resumedInitial.Status != ProjectWaitStatusSatisfied || resumedInitial.Paused {
		t.Fatalf("ResumeWait initial = %+v changed=%v err=%v", resumedInitial, changed, err)
	}
	if wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, initial.WaitID); err != nil ||
		len(wakeups) != 1 || wakeups[0].Outcome != ProjectWaitStatusSatisfied {
		t.Fatalf("initially paused wakeups after resume = %+v err=%v", wakeups, err)
	}
}

func lcWaitSetShortWaitExit(t *testing.T) {
	ctx := context.Background()
	clock := newLCWaitSetClock()
	_, receiver := lcOpenMessagePair(t)
	receiver.now = clock.Now
	ws := receiver.WaitSet()
	ws.pollInterval = 10 * time.Millisecond
	ws.sleep = func(_ context.Context, d time.Duration) error {
		clock.Advance(d)
		return nil
	}
	wait, _, err := ws.RegisterWait(ctx, lcWaitSetExternalRegistration("wait-short-timeout", "any",
		lcWaitSetExternalCond("cond-job", "job-short")))
	if err != nil {
		t.Fatalf("register timeout wait: %v", err)
	}
	result, settled, err := ws.ShortWait(ctx, wait.WaitID, 50*time.Millisecond)
	if err != nil || settled || result.Status != ProjectWaitStatusWaiting {
		t.Fatalf("ShortWait timeout = %+v settled=%v err=%v, want waiting false", result, settled, err)
	}
	persisted, err := receiver.ProjectWait().GetWait(ctx, wait.WaitID)
	if err != nil || persisted.Status != ProjectWaitStatusWaiting || persisted.Paused {
		t.Fatalf("wait after ShortWait timeout = %+v err=%v, must stay persistent", persisted, err)
	}
	if wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, wait.WaitID); err != nil || len(wakeups) != 0 {
		t.Fatalf("wakeups after ShortWait timeout = %+v err=%v, want none", wakeups, err)
	}
	if _, applied, err := ws.ObserveSource(ctx, wait.WaitID, "cond-job",
		lcWaitSetExternalObs("job-short", "v1", ProjectWaitObservationSatisfied)); err != nil || !applied {
		t.Fatalf("observe after short wait exit applied=%v err=%v", applied, err)
	}

	// 短等期间条件命中应返回 settled=true；轮询用假睡眠推进假时钟。
	hitWait, _, err := ws.RegisterWait(ctx, lcWaitSetExternalRegistration("wait-short-hit", "any",
		lcWaitSetExternalCond("cond-job", "job-hit")))
	if err != nil {
		t.Fatalf("register hit wait: %v", err)
	}
	calls := 0
	ws.sleep = func(sleepCtx context.Context, d time.Duration) error {
		clock.Advance(d)
		calls++
		if calls == 2 {
			_, _, err := ws.ObserveSource(sleepCtx, hitWait.WaitID, "cond-job",
				lcWaitSetExternalObs("job-hit", "v2", ProjectWaitObservationSatisfied))
			return err
		}
		return nil
	}
	hit, settled, err := ws.ShortWait(ctx, hitWait.WaitID, time.Second)
	if err != nil || !settled || hit.Status != ProjectWaitStatusSatisfied || calls != 2 {
		t.Fatalf("ShortWait hit = %+v settled=%v calls=%d err=%v", hit, settled, calls, err)
	}
	if wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, hitWait.WaitID); err != nil || len(wakeups) != 1 {
		t.Fatalf("hit wakeups = %+v err=%v, want one", wakeups, err)
	}
}

func lcWaitSetLateCancelAndEvents(t *testing.T) {
	ctx := context.Background()
	clock := newLCWaitSetClock()
	_, receiver := lcOpenMessagePair(t)
	receiver.now = clock.Now
	ws := receiver.WaitSet()

	settled, _, err := ws.RegisterWait(ctx, lcWaitSetExternalRegistration("wait-late-cancel", "any",
		lcWaitSetExternalCond("cond-job", "job-late")))
	if err != nil {
		t.Fatalf("register late cancel wait: %v", err)
	}
	settled, applied, err := ws.ObserveSource(ctx, settled.WaitID, "cond-job",
		lcWaitSetExternalObs("job-late", "v1", ProjectWaitObservationSatisfied))
	if err != nil || !applied || settled.Status != ProjectWaitStatusSatisfied {
		t.Fatalf("settle wait = %+v applied=%v err=%v", settled, applied, err)
	}
	afterCancel, changed, err := receiver.ProjectWait().CancelWait(ctx, settled.WaitID, "late cancel")
	if err != nil || changed || afterCancel.Status != ProjectWaitStatusSatisfied ||
		afterCancel.TriggerSourceID != "job-late" {
		t.Fatalf("late CancelWait = %+v changed=%v err=%v, must not alter settled wait", afterCancel, changed, err)
	}
	if afterCancel.Conditions[0].Status != ProjectWaitConditionSatisfied {
		t.Fatalf("late cancel changed satisfied condition: %+v", afterCancel.Conditions)
	}
	wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, settled.WaitID)
	if err != nil || len(wakeups) != 1 || wakeups[0].Status != ProjectWaitWakeupPending {
		t.Fatalf("wakeups after late cancel = %+v err=%v, must remain pending", wakeups, err)
	}
	if paused, changed, err := receiver.ProjectWait().PauseWait(ctx, settled.WaitID); err != nil || changed || paused.Paused {
		t.Fatalf("PauseWait on settled = %+v changed=%v err=%v, want no-op", paused, changed, err)
	}

	cancelled, _, err := ws.RegisterWait(ctx, lcWaitSetExternalRegistration("wait-cancelled", "any",
		lcWaitSetExternalCond("cond-job", "job-cancel")))
	if err != nil {
		t.Fatalf("register cancelled wait: %v", err)
	}
	cancelled, changed, err = receiver.ProjectWait().CancelWait(ctx, cancelled.WaitID, "owner cancelled")
	if err != nil || !changed || cancelled.Status != ProjectWaitStatusCancelled ||
		cancelled.Conditions[0].Status != ProjectWaitConditionCancelled || cancelled.SettledAt.IsZero() {
		t.Fatalf("CancelWait = %+v changed=%v err=%v", cancelled, changed, err)
	}
	late, applied, err := ws.ObserveSource(ctx, cancelled.WaitID, "cond-job",
		lcWaitSetExternalObs("job-cancel", "v2", ProjectWaitObservationSatisfied))
	if err != nil || applied || late.Status != ProjectWaitStatusCancelled {
		t.Fatalf("late event after cancel = %+v applied=%v err=%v, must not revive", late, applied, err)
	}
	if got := lcWaitSetSignalCount(t, receiver, cancelled.WaitID); got != 0 {
		t.Fatalf("signals after late event = %d, want 0", got)
	}
	if wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, cancelled.WaitID); err != nil || len(wakeups) != 0 {
		t.Fatalf("cancelled wakeups = %+v err=%v, want none", wakeups, err)
	}
	if _, changed, err := receiver.ProjectWait().CancelWait(ctx, cancelled.WaitID, "again"); err != nil || changed {
		t.Fatalf("second CancelWait changed=%v err=%v, want no-op", changed, err)
	}
	if result, settled, err := ws.ShortWait(ctx, cancelled.WaitID, time.Second); err != nil || settled ||
		result.Status != ProjectWaitStatusCancelled {
		t.Fatalf("ShortWait on cancelled = %+v settled=%v err=%v", result, settled, err)
	}
}
