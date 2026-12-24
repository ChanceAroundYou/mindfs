package kanban

import (
	"context"
	"errors"
	"testing"
)

// lcWaitSetObserver 是 4b 自定义观察源的测试替身：SnapshotWait/BackfillWait 由
// 用例注入，用于验证先落库后查快照、补读登记窗口、快照失败重试与 Run 匹配。
type lcWaitSetObserver struct {
	snapshotCalls int
	backfillCalls int
	snapshot      func(ctx context.Context, cond ProjectWaitCondition) (ProjectWaitObservation, bool, error)
	backfill      func(ctx context.Context, cond ProjectWaitCondition) ([]ProjectWaitObservation, error)
}

func (o *lcWaitSetObserver) SnapshotWait(ctx context.Context, cond ProjectWaitCondition) (ProjectWaitObservation, bool, error) {
	o.snapshotCalls++
	if o.snapshot != nil {
		return o.snapshot(ctx, cond)
	}
	return ProjectWaitObservation{}, false, nil
}

func (o *lcWaitSetObserver) BackfillWait(ctx context.Context, cond ProjectWaitCondition) ([]ProjectWaitObservation, error) {
	o.backfillCalls++
	if o.backfill != nil {
		return o.backfill(ctx, cond)
	}
	return nil, nil
}

func lcWaitSetExternalRegistration(waitID, mode string, conds ...ProjectWaitConditionSpec) ProjectWaitRegistration {
	return ProjectWaitRegistration{
		WaitID:     waitID,
		RootID:     "root-a",
		ProjectID:  "proj-a",
		SessionKey: "session-waiter",
		OwnerRef:   "owner:main-session",
		RunID:      "run-7",
		Mode:       ProjectWaitMode(mode),
		Target:     lcWaitSetTarget("next-step"),
		Conditions: conds,
	}
}

func lcWaitSetExternalCond(id, sourceID string) ProjectWaitConditionSpec {
	return ProjectWaitConditionSpec{
		ConditionID: id,
		SourceKind:  ProjectWaitSourceExternal,
		SourceID:    sourceID,
		Expect:      "done",
	}
}

func lcWaitSetExternalObs(sourceID, version string, status ProjectWaitObservationStatus) ProjectWaitObservation {
	return ProjectWaitObservation{
		SourceKind:    ProjectWaitSourceExternal,
		SourceID:      sourceID,
		RunID:         "run-7",
		ChangeVersion: version,
		Status:        status,
		Reason:        "observed " + version,
	}
}

func lcWaitSetSignalCount(t *testing.T, store *TaskStore, waitID string) int {
	t.Helper()
	var count int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM project_wait_signals WHERE wait_id = ?`, waitID).Scan(&count); err != nil {
		t.Fatalf("count wait signals: %v", err)
	}
	return count
}

// lcWaitSetPersistBeforeSnapshot 验证登记先提交等待与条件，再调用观察源的快照，
// 并通过 BackfillWait 补读登记窗口；补读里的 satisfied 事件即使快照还是 pending
// 也能命中，重复版本按等待号/来源/变化版本去重。
func lcWaitSetPersistBeforeSnapshot(t *testing.T) {
	ctx := context.Background()
	clock := newLCWaitSetClock()
	_, receiver := lcOpenMessagePair(t)
	receiver.now = clock.Now
	observer := &lcWaitSetObserver{}
	observer.snapshot = func(ctx context.Context, cond ProjectWaitCondition) (ProjectWaitObservation, bool, error) {
		persisted, err := receiver.ProjectWait().GetWait(ctx, "wait-save-first")
		if err != nil {
			return ProjectWaitObservation{}, false, errors.New("snapshot ran before wait persisted: " + err.Error())
		}
		if persisted.Status != ProjectWaitStatusWaiting || persisted.OwnerRef != "owner:main-session" ||
			persisted.RunID != "run-7" || len(persisted.Conditions) != 1 ||
			string(persisted.Target) != string(lcWaitSetTarget("next-step")) {
			return ProjectWaitObservation{}, false, errors.New("persisted wait fields incomplete before snapshot")
		}
		if cond.SeenVersion != "v1" {
			return ProjectWaitObservation{}, false, errors.New("snapshot condition lost initial seen version")
		}
		return ProjectWaitObservation{
			SourceKind: ProjectWaitSourceExternal, SourceID: "job-1", RunID: "run-7",
			ChangeVersion: "v5", Status: ProjectWaitObservationPending, Reason: "still running",
		}, true, nil
	}
	observer.backfill = func(ctx context.Context, cond ProjectWaitCondition) ([]ProjectWaitObservation, error) {
		if cond.SeenVersion != "v1" || cond.RunID != "run-7" {
			return nil, errors.New("backfill condition did not carry registration cursor/run")
		}
		return []ProjectWaitObservation{
			lcWaitSetExternalObs("job-1", "v3", ProjectWaitObservationSatisfied),
			lcWaitSetExternalObs("job-1", "v3", ProjectWaitObservationSatisfied),
		}, nil
	}
	ws := receiver.WaitSet()
	ws.RegisterObserver(ProjectWaitSourceExternal, observer)
	reg := lcWaitSetExternalRegistration("wait-save-first", "any", ProjectWaitConditionSpec{
		ConditionID: "cond-job", SourceKind: ProjectWaitSourceExternal, SourceID: "job-1",
		Expect: "done", SeenVersion: "v1",
	})
	wait, created, err := ws.RegisterWait(ctx, reg)
	if err != nil || !created {
		t.Fatalf("RegisterWait = created=%v err=%v", created, err)
	}
	if observer.snapshotCalls != 1 || observer.backfillCalls != 1 {
		t.Fatalf("observer calls snapshot=%d backfill=%d, want 1/1", observer.snapshotCalls, observer.backfillCalls)
	}
	if wait.Status != ProjectWaitStatusSatisfied || wait.TriggerChangeVersion != "v3" {
		t.Fatalf("wait = status %q trigger %q, want satisfied/v3 from backfill window", wait.Status, wait.TriggerChangeVersion)
	}
	if got := lcWaitSetSignalCount(t, receiver, wait.WaitID); got != 2 {
		t.Fatalf("signals = %d, want 2 (pending v5 + deduped satisfied v3)", got)
	}
	wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, wait.WaitID)
	if err != nil || len(wakeups) != 1 || wakeups[0].ChangeVersion != "v3" {
		t.Fatalf("wakeups = %+v err=%v, want single v3 reference", wakeups, err)
	}
}

func lcWaitSetSnapshotErrorKeepsWait(t *testing.T) {
	ctx := context.Background()
	clock := newLCWaitSetClock()
	_, receiver := lcOpenMessagePair(t)
	receiver.now = clock.Now
	observer := &lcWaitSetObserver{}
	boom := errors.New("snapshot backend unavailable")
	observer.snapshot = func(context.Context, ProjectWaitCondition) (ProjectWaitObservation, bool, error) {
		return ProjectWaitObservation{}, false, boom
	}
	ws := receiver.WaitSet()
	ws.RegisterObserver(ProjectWaitSourceExternal, observer)
	reg := lcWaitSetExternalRegistration("wait-snapshot-retry", "any",
		lcWaitSetExternalCond("cond-job", "job-err"))
	_, created, err := ws.RegisterWait(ctx, reg)
	if !errors.Is(err, boom) || !created {
		t.Fatalf("first RegisterWait = created=%v err=%v, want snapshot error", created, err)
	}
	persisted, err := receiver.ProjectWait().GetWait(ctx, reg.WaitID)
	if err != nil || persisted.Status != ProjectWaitStatusWaiting {
		t.Fatalf("persisted wait after snapshot error = %+v err=%v, want waiting", persisted, err)
	}
	observer.snapshot = func(context.Context, ProjectWaitCondition) (ProjectWaitObservation, bool, error) {
		return lcWaitSetExternalObs("job-err", "v2", ProjectWaitObservationSatisfied), true, nil
	}
	wait, createdAgain, err := ws.RegisterWait(ctx, reg)
	if err != nil || createdAgain || wait.Status != ProjectWaitStatusSatisfied {
		t.Fatalf("retry RegisterWait = %+v created=%v err=%v, want existing wait satisfied", wait, createdAgain, err)
	}
	if observer.snapshotCalls != 2 {
		t.Fatalf("snapshot calls = %d, want 2 (initial error + retry recovery)", observer.snapshotCalls)
	}
}

// lcWaitSetReceiptSources 覆盖 3a 收件收据与投递收据的两种入口：登记时快照
// 回读（先回复后登记）和后续直接 ObserveInboxReceipt / ObserveDeliveryReceipt。
func lcWaitSetReceiptSources(t *testing.T) {
	ctx := context.Background()
	clock := newLCWaitSetClock()
	sender, receiver := lcOpenMessagePair(t)
	sender.now = clock.Now
	receiver.now = clock.Now

	// 收件收据：received 时登记保持 waiting，处理后才命中；重复观察不再写唤醒。
	inbox := receiver.ProjectInbox()
	inboxWaitID := "wait-inbox-direct"
	req := ProjectInboxRequest{
		RequestID: "req-inbox-direct", Scope: ProjectInboxScope{RootID: "root-a", ProjectID: "proj-a", TaskID: "task-inbox"},
		Body: "wait for processed",
	}
	if _, _, err := inbox.Receive(ctx, req); err != nil {
		t.Fatalf("Receive: %v", err)
	}
	ws := receiver.WaitSet()
	reg := lcWaitSetRegistration(inboxWaitID, req.RequestID)
	wait, _, err := ws.RegisterWait(ctx, reg)
	if err != nil || wait.Status != ProjectWaitStatusWaiting {
		t.Fatalf("register before processed = %+v err=%v, want waiting", wait, err)
	}
	if len(wait.Conditions) != 1 || wait.Conditions[0].SeenVersion == "" {
		t.Fatalf("pending receipt observation did not advance seen version: %+v", wait.Conditions)
	}
	target := ProjectInboxTarget{RootID: "root-a", ProjectID: "proj-a", TaskID: "task-inbox"}
	if _, _, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: req.RequestID, TurnID: "turn-inbox", Target: target,
	}); err != nil {
		t.Fatalf("Consume: %v", err)
	}
	if _, _, err := inbox.ConfirmProcessed(ctx, ProjectInboxProcessRequest{
		RequestID: req.RequestID, Evidence: "reply:inbox-direct",
	}); err != nil {
		t.Fatalf("ConfirmProcessed: %v", err)
	}
	hit, applied, err := ws.ObserveInboxReceipt(ctx, inboxWaitID, "cond-reply", req.RequestID)
	if err != nil || !applied || hit.Status != ProjectWaitStatusSatisfied {
		t.Fatalf("ObserveInboxReceipt = %+v applied=%v err=%v", hit, applied, err)
	}
	if _, appliedAgain, err := ws.ObserveInboxReceipt(ctx, inboxWaitID, "cond-reply", req.RequestID); err != nil || appliedAgain {
		t.Fatalf("duplicate ObserveInboxReceipt applied=%v err=%v, want false/nil", appliedAgain, err)
	}

	// 投递收据：登记时从保存的 processed 收据直接命中（先回复后登记），不重发。
	link := &lcMessageLink{online: true, target: receiver, lookupEnabled: true}
	delivery := sender.ProjectDelivery(link)
	reqProcessed := ProjectInboxRequest{
		RequestID: "req-delivery-processed", Scope: ProjectInboxScope{RootID: "root-a", ProjectID: "proj-a", TaskID: "task-delivery"},
		Body: "replied before delivery waiter",
	}
	if _, _, err := delivery.Submit(ctx, reqProcessed); err != nil {
		t.Fatalf("Submit processed: %v", err)
	}
	if _, err := delivery.Deliver(ctx, reqProcessed.RequestID); err != nil {
		t.Fatalf("Deliver processed: %v", err)
	}
	deliveryTarget := ProjectInboxTarget{RootID: "root-a", ProjectID: "proj-a", TaskID: "task-delivery"}
	if _, _, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: reqProcessed.RequestID, TurnID: "turn-delivery-1", Target: deliveryTarget,
	}); err != nil {
		t.Fatalf("Consume delivery: %v", err)
	}
	if _, _, err := inbox.ConfirmProcessed(ctx, ProjectInboxProcessRequest{
		RequestID: reqProcessed.RequestID, Evidence: "reply:delivery-1",
	}); err != nil {
		t.Fatalf("ConfirmProcessed delivery: %v", err)
	}
	if _, found, err := delivery.RefreshReceipt(ctx, reqProcessed.RequestID); err != nil || !found {
		t.Fatalf("RefreshReceipt = found=%v err=%v", found, err)
	}
	senderWS := sender.WaitSet()
	senderWS.SetDeliveryStore(delivery)
	deliveryReg := lcWaitSetRegistration("wait-delivery-snapshot", reqProcessed.RequestID)
	deliveryReg.Conditions = []ProjectWaitConditionSpec{{
		ConditionID: "cond-delivery", SourceKind: ProjectWaitSourceDeliveryReceipt,
		SourceID: reqProcessed.RequestID, Expect: "processed",
	}}
	dwait, created, err := senderWS.RegisterWait(ctx, deliveryReg)
	if err != nil || !created || dwait.Status != ProjectWaitStatusSatisfied {
		t.Fatalf("delivery receipt snapshot register = %+v created=%v err=%v", dwait, created, err)
	}
	if got := link.deliverCount(); got != 1 {
		t.Fatalf("deliver calls = %d, want 1 (receipt snapshot must not resend)", got)
	}

	// 第二笔先只投递未处理：登记保持 waiting；刷新收据后直接观察才命中一次。
	reqPending := reqProcessed
	reqPending.RequestID = "req-delivery-pending"
	if _, _, err := delivery.Submit(ctx, reqPending); err != nil {
		t.Fatalf("Submit pending: %v", err)
	}
	if _, err := delivery.Deliver(ctx, reqPending.RequestID); err != nil {
		t.Fatalf("Deliver pending: %v", err)
	}
	pendingReg := lcWaitSetRegistration("wait-delivery-direct", reqPending.RequestID)
	pendingReg.Conditions = []ProjectWaitConditionSpec{{
		ConditionID: "cond-delivery", SourceKind: ProjectWaitSourceDeliveryReceipt,
		SourceID: reqPending.RequestID, Expect: "processed",
	}}
	pwait, _, err := senderWS.RegisterWait(ctx, pendingReg)
	if err != nil || pwait.Status != ProjectWaitStatusWaiting {
		t.Fatalf("delivery pending register = %+v err=%v, want waiting", pwait, err)
	}
	if _, _, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: reqPending.RequestID, TurnID: "turn-delivery-2", Target: deliveryTarget,
	}); err != nil {
		t.Fatalf("Consume pending delivery: %v", err)
	}
	if _, _, err := inbox.ConfirmProcessed(ctx, ProjectInboxProcessRequest{
		RequestID: reqPending.RequestID, Evidence: "reply:delivery-2",
	}); err != nil {
		t.Fatalf("ConfirmProcessed pending delivery: %v", err)
	}
	if _, found, err := delivery.RefreshReceipt(ctx, reqPending.RequestID); err != nil || !found {
		t.Fatalf("RefreshReceipt pending = found=%v err=%v", found, err)
	}
	hit, applied, err = senderWS.ObserveDeliveryReceipt(ctx, "wait-delivery-direct", "cond-delivery", reqPending.RequestID)
	if err != nil || !applied || hit.Status != ProjectWaitStatusSatisfied {
		t.Fatalf("ObserveDeliveryReceipt = %+v applied=%v err=%v", hit, applied, err)
	}
	if _, appliedAgain, err := senderWS.ObserveDeliveryReceipt(ctx, "wait-delivery-direct", "cond-delivery", reqPending.RequestID); err != nil || appliedAgain {
		t.Fatalf("duplicate ObserveDeliveryReceipt applied=%v err=%v, want false/nil", appliedAgain, err)
	}
	wakeups, err := sender.ProjectWait().ListWakeupsByWait(ctx, "wait-delivery-direct")
	if err != nil || len(wakeups) != 1 {
		t.Fatalf("delivery wakeups = %+v err=%v, want 1", wakeups, err)
	}
}

func lcWaitSetSourceAndRunMismatch(t *testing.T) {
	ctx := context.Background()
	clock := newLCWaitSetClock()
	_, receiver := lcOpenMessagePair(t)
	receiver.now = clock.Now
	ws := receiver.WaitSet()
	reg := lcWaitSetExternalRegistration("wait-run-match", "any",
		lcWaitSetExternalCond("cond-job", "job-run"))
	wait, _, err := ws.RegisterWait(ctx, reg)
	if err != nil || wait.Status != ProjectWaitStatusWaiting {
		t.Fatalf("RegisterWait = %+v err=%v", wait, err)
	}
	wrongRun := lcWaitSetExternalObs("job-run", "v1", ProjectWaitObservationSatisfied)
	wrongRun.RunID = "run-other"
	if _, applied, err := ws.ObserveSource(ctx, wait.WaitID, "cond-job", wrongRun); !errors.Is(err, ErrProjectWaitSourceMismatch) || applied {
		t.Fatalf("wrong run observation = applied=%v err=%v, want mismatch", applied, err)
	}
	wrongSource := lcWaitSetExternalObs("job-other", "v2", ProjectWaitObservationSatisfied)
	if _, applied, err := ws.ObserveSource(ctx, wait.WaitID, "cond-job", wrongSource); !errors.Is(err, ErrProjectWaitSourceMismatch) || applied {
		t.Fatalf("wrong source observation = applied=%v err=%v, want mismatch", applied, err)
	}
	if persisted, err := receiver.ProjectWait().GetWait(ctx, wait.WaitID); err != nil ||
		persisted.Status != ProjectWaitStatusWaiting || persisted.Cursor != "" {
		t.Fatalf("mismatched observations mutated wait: %+v err=%v", persisted, err)
	}
	if got := lcWaitSetSignalCount(t, receiver, wait.WaitID); got != 0 {
		t.Fatalf("signals after mismatches = %d, want 0", got)
	}
	hit, applied, err := ws.ObserveSource(ctx, wait.WaitID, "cond-job",
		lcWaitSetExternalObs("job-run", "v3", ProjectWaitObservationSatisfied))
	if err != nil || !applied || hit.Status != ProjectWaitStatusSatisfied || hit.Cursor != "v3" {
		t.Fatalf("matching observation = %+v applied=%v err=%v", hit, applied, err)
	}
}
