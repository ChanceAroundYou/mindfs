package kanban

import (
	"context"
	"testing"
)

// lcWaitSetSimultaneous 用假时钟同一时刻并发命中 any 模式的两个条件：只能有一个
// 事务完成结算并写入一条待投递引用，另一个看到终态后作为迟到事件忽略。
func lcWaitSetSimultaneous(t *testing.T) {
	ctx := context.Background()
	clock := newLCWaitSetClock()
	_, receiver := lcOpenMessagePair(t)
	receiver.now = clock.Now
	ws := receiver.WaitSet()
	reg := lcWaitSetExternalRegistration("wait-simultaneous", "any",
		lcWaitSetExternalCond("cond-a", "job-a"),
		lcWaitSetExternalCond("cond-b", "job-b"))
	wait, _, err := ws.RegisterWait(ctx, reg)
	if err != nil || wait.Status != ProjectWaitStatusWaiting {
		t.Fatalf("RegisterWait = %+v err=%v", wait, err)
	}
	errc := make(chan error, 2)
	for _, job := range []string{"a", "b"} {
		go func(job string) {
			_, _, err := ws.ObserveSource(ctx, wait.WaitID, "cond-"+job,
				lcWaitSetExternalObs("job-"+job, "v1", ProjectWaitObservationSatisfied))
			errc <- err
		}(job)
	}
	for i := 0; i < 2; i++ {
		if err := <-errc; err != nil {
			t.Fatalf("concurrent ObserveSource: %v", err)
		}
	}
	final, err := receiver.ProjectWait().GetWait(ctx, wait.WaitID)
	if err != nil || final.Status != ProjectWaitStatusSatisfied {
		t.Fatalf("final wait = %+v err=%v, want satisfied", final, err)
	}
	wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, wait.WaitID)
	if err != nil || len(wakeups) != 1 || wakeups[0].Status != ProjectWaitWakeupPending {
		t.Fatalf("wakeups = %+v err=%v, want exactly one pending", wakeups, err)
	}
	if got := lcWaitSetSignalCount(t, receiver, wait.WaitID); got != 1 {
		t.Fatalf("signals = %d, want 1 winning observation", got)
	}
	satisfied := 0
	for _, cond := range final.Conditions {
		if cond.Status == ProjectWaitConditionSatisfied {
			satisfied++
		}
	}
	if satisfied != 1 {
		t.Fatalf("satisfied conditions = %d, want 1 (%+v)", satisfied, final.Conditions)
	}
}

func lcWaitSetAnyMode(t *testing.T) {
	ctx := context.Background()
	clock := newLCWaitSetClock()
	_, receiver := lcOpenMessagePair(t)
	receiver.now = clock.Now
	ws := receiver.WaitSet()

	// 任一命中：第一个满足即结算，兄弟条件取消，之后的满足不再改变终态。
	first, _, err := ws.RegisterWait(ctx, lcWaitSetExternalRegistration("wait-any-first", "any",
		lcWaitSetExternalCond("cond-a", "job-a"),
		lcWaitSetExternalCond("cond-b", "job-b")))
	if err != nil || first.Status != ProjectWaitStatusWaiting {
		t.Fatalf("register any = %+v err=%v", first, err)
	}
	hit, applied, err := ws.ObserveSource(ctx, first.WaitID, "cond-a",
		lcWaitSetExternalObs("job-a", "va1", ProjectWaitObservationSatisfied))
	if err != nil || !applied || hit.Status != ProjectWaitStatusSatisfied ||
		hit.TriggerSourceKind != ProjectWaitSourceExternal || hit.TriggerSourceID != "job-a" ||
		hit.TriggerChangeVersion != "va1" {
		t.Fatalf("any first hit = %+v applied=%v err=%v", hit, applied, err)
	}
	if hit.Conditions[0].Status != ProjectWaitConditionSatisfied ||
		hit.Conditions[1].Status != ProjectWaitConditionCancelled {
		t.Fatalf("any conditions = %+v, want satisfied + cancelled", hit.Conditions)
	}
	late, applied, err := ws.ObserveSource(ctx, first.WaitID, "cond-b",
		lcWaitSetExternalObs("job-b", "vb1", ProjectWaitObservationSatisfied))
	if err != nil || applied || late.Status != ProjectWaitStatusSatisfied || late.TriggerSourceID != "job-a" {
		t.Fatalf("late sibling after any settle = %+v applied=%v err=%v", late, applied, err)
	}
	if wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, first.WaitID); err != nil || len(wakeups) != 1 {
		t.Fatalf("any wakeups = %+v err=%v, want 1", wakeups, err)
	}

	// 任一模式提前异常：异常立即结算为 exception，即使另一个条件还没完成。
	second, _, err := ws.RegisterWait(ctx, lcWaitSetExternalRegistration("wait-any-exception", "any",
		lcWaitSetExternalCond("cond-a", "job-a"),
		lcWaitSetExternalCond("cond-b", "job-b")))
	if err != nil {
		t.Fatalf("register exception wait: %v", err)
	}
	failed, applied, err := ws.ObserveSource(ctx, second.WaitID, "cond-a",
		lcWaitSetExternalObs("job-a", "ve1", ProjectWaitObservationException))
	if err != nil || !applied || failed.Status != ProjectWaitStatusException ||
		failed.TriggerSourceID != "job-a" {
		t.Fatalf("early exception = %+v applied=%v err=%v", failed, applied, err)
	}
	if failed.Conditions[0].Status != ProjectWaitConditionException ||
		failed.Conditions[1].Status != ProjectWaitConditionCancelled {
		t.Fatalf("exception conditions = %+v", failed.Conditions)
	}
	wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, second.WaitID)
	if err != nil || len(wakeups) != 1 || wakeups[0].Outcome != ProjectWaitStatusException {
		t.Fatalf("exception wakeups = %+v err=%v, want exception outcome", wakeups, err)
	}
}

func lcWaitSetAllModeAndDedupe(t *testing.T) {
	ctx := context.Background()
	clock := newLCWaitSetClock()
	_, receiver := lcOpenMessagePair(t)
	receiver.now = clock.Now
	ws := receiver.WaitSet()

	// 全部模式跨同一时刻累计：第一个满足不结算，第二个满足才结算，且同刻只写一条唤醒。
	all, _, err := ws.RegisterWait(ctx, lcWaitSetExternalRegistration("wait-all", "all",
		lcWaitSetExternalCond("cond-a", "job-a"),
		lcWaitSetExternalCond("cond-b", "job-b")))
	if err != nil || all.Status != ProjectWaitStatusWaiting {
		t.Fatalf("register all = %+v err=%v", all, err)
	}
	partial, _, err := receiver.ProjectWait().ApplyObservation(ctx, all.WaitID, "cond-a",
		lcWaitSetExternalObs("job-a", "va1", ProjectWaitObservationSatisfied))
	if err != nil || partial.Status != ProjectWaitStatusWaiting {
		t.Fatalf("all partial = %+v err=%v, want waiting", partial, err)
	}
	if partial.Conditions[0].Status != ProjectWaitConditionSatisfied ||
		partial.Conditions[1].Status != ProjectWaitConditionPending {
		t.Fatalf("all partial conditions = %+v", partial.Conditions)
	}
	if wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, all.WaitID); err != nil || len(wakeups) != 0 {
		t.Fatalf("wakeups after partial = %+v err=%v, want none", wakeups, err)
	}
	complete, _, err := receiver.ProjectWait().ApplyObservation(ctx, all.WaitID, "cond-b",
		lcWaitSetExternalObs("job-b", "vb1", ProjectWaitObservationSatisfied))
	if err != nil || complete.Status != ProjectWaitStatusSatisfied || !complete.SettledAt.Equal(clock.Now()) {
		t.Fatalf("all complete = %+v err=%v, want satisfied at same fake instant", complete, err)
	}
	wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, all.WaitID)
	if err != nil || len(wakeups) != 1 || wakeups[0].ChangeVersion != "vb1" {
		t.Fatalf("all wakeups = %+v err=%v, want one vb1 reference", wakeups, err)
	}
	if again, _, err := receiver.ProjectWait().ApplyObservation(ctx, all.WaitID, "cond-a",
		lcWaitSetExternalObs("job-a", "va2", ProjectWaitObservationSatisfied)); err != nil ||
		again.TriggerChangeVersion != "vb1" || again.Status != ProjectWaitStatusSatisfied {
		t.Fatalf("late event on settled all wait = %+v err=%v", again, err)
	}

	// 全部模式中异常也是提前终态：不用等其他条件满足，已满足的兄弟保持记录。
	exceptionWait, _, err := ws.RegisterWait(ctx, lcWaitSetExternalRegistration("wait-all-exception", "all",
		lcWaitSetExternalCond("cond-a", "job-ae"),
		lcWaitSetExternalCond("cond-b", "job-be")))
	if err != nil {
		t.Fatalf("register all exception wait: %v", err)
	}
	if got, _, err := receiver.ProjectWait().ApplyObservation(ctx, exceptionWait.WaitID, "cond-a",
		lcWaitSetExternalObs("job-ae", "vae1", ProjectWaitObservationSatisfied)); err != nil ||
		got.Status != ProjectWaitStatusWaiting {
		t.Fatalf("all exception first satisfied = %+v err=%v", got, err)
	}
	failed, _, err := receiver.ProjectWait().ApplyObservation(ctx, exceptionWait.WaitID, "cond-b",
		lcWaitSetExternalObs("job-be", "vbe1", ProjectWaitObservationException))
	if err != nil || failed.Status != ProjectWaitStatusException ||
		failed.TriggerSourceID != "job-be" ||
		failed.Conditions[0].Status != ProjectWaitConditionSatisfied ||
		failed.Conditions[1].Status != ProjectWaitConditionException {
		t.Fatalf("all exception result = %+v err=%v", failed, err)
	}
	if wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, exceptionWait.WaitID); err != nil ||
		len(wakeups) != 1 || wakeups[0].Outcome != ProjectWaitStatusException {
		t.Fatalf("all exception wakeups = %+v err=%v", wakeups, err)
	}

	// 去重按等待号/来源/变化版本：同一 pending 版本重放不再更新/写信号；
	// satisfied 版本重放因终态也不再产生第二条唤醒。
	dedupe, _, err := ws.RegisterWait(ctx, lcWaitSetExternalRegistration("wait-dedupe", "any",
		lcWaitSetExternalCond("cond-a", "job-dedupe")))
	if err != nil {
		t.Fatalf("register dedupe: %v", err)
	}
	pending := lcWaitSetExternalObs("job-dedupe", "vd1", ProjectWaitObservationPending)
	first, applied, err := receiver.ProjectWait().ApplyObservation(ctx, dedupe.WaitID, "cond-a", pending)
	if err != nil || !applied || first.Status != ProjectWaitStatusWaiting || first.Cursor != "vd1" {
		t.Fatalf("first pending = %+v applied=%v err=%v", first, applied, err)
	}
	second, applied, err := receiver.ProjectWait().ApplyObservation(ctx, dedupe.WaitID, "cond-a", pending)
	if err != nil || applied || second.Cursor != "vd1" {
		t.Fatalf("duplicate pending = %+v applied=%v err=%v, want ignored", second, applied, err)
	}
	if got := lcWaitSetSignalCount(t, receiver, dedupe.WaitID); got != 1 {
		t.Fatalf("signals after duplicate pending = %d, want 1", got)
	}
	hitObs := lcWaitSetExternalObs("job-dedupe", "vd2", ProjectWaitObservationSatisfied)
	hit, applied, err := receiver.ProjectWait().ApplyObservation(ctx, dedupe.WaitID, "cond-a", hitObs)
	if err != nil || !applied || hit.Status != ProjectWaitStatusSatisfied || hit.Cursor != "vd2" {
		t.Fatalf("satisfied hit = %+v applied=%v err=%v", hit, applied, err)
	}
	dup, applied, err := receiver.ProjectWait().ApplyObservation(ctx, dedupe.WaitID, "cond-a", hitObs)
	if err != nil || applied || dup.Status != ProjectWaitStatusSatisfied {
		t.Fatalf("duplicate satisfied = %+v applied=%v err=%v", dup, applied, err)
	}
	wakeups, err = receiver.ProjectWait().ListWakeupsByWait(ctx, dedupe.WaitID)
	if err != nil || len(wakeups) != 1 || wakeups[0].ChangeVersion != "vd2" {
		t.Fatalf("dedupe wakeups = %+v err=%v, want one", wakeups, err)
	}
}
