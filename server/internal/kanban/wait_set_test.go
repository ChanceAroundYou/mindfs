package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
)

// Project Router 4a 持久等待与回执恢复（G-WTQ，docs/plans/2026-12-23-task-lifecycle.md）。
//
// TestLCWaitSet 用假时钟与隔离设备库验证：先回复后登记不漏唤醒、登记先落库再查
// 快照并补读窗口、任一/全部模式与提前异常、同一事件去重、跨重启累计、暂停期间
// 只记录不结算、短等退出不撤销持久等待、取消后迟到事件不复活，以及唤醒账本的
// 认领/到期/回收/重试/清理。观察源复用 3a 的 ProjectInboxStore.GetReceipt 与投递收据。

type lcWaitSetClock struct {
	mu sync.Mutex
	t  time.Time
}

func newLCWaitSetClock() *lcWaitSetClock {
	return &lcWaitSetClock{t: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)}
}

func (c *lcWaitSetClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *lcWaitSetClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	return c.t
}

func lcWaitSetTarget(label string) json.RawMessage {
	raw, _ := json.Marshal(map[string]string{"next": label})
	return raw
}

func lcWaitSetInboxCondition(waitID, conditionID, requestID string) ProjectWaitConditionSpec {
	return ProjectWaitConditionSpec{
		ConditionID: conditionID,
		SourceKind:  ProjectWaitSourceInboxReceipt,
		SourceID:    requestID,
		Expect:      "processed",
	}
}

func lcWaitSetRegistration(waitID, requestID string) ProjectWaitRegistration {
	return ProjectWaitRegistration{
		WaitID:     waitID,
		RootID:     "root-a",
		ProjectID:  "proj-a",
		SessionKey: "session-waiter",
		OwnerRef:   "owner:main-session",
		Mode:       ProjectWaitModeAny,
		Target:     lcWaitSetTarget("continue-after-reply"),
		Conditions: []ProjectWaitConditionSpec{lcWaitSetInboxCondition(waitID, "cond-reply", requestID)},
	}
}

// lcWaitSetReplyProcessed 模拟「回复已先发生于登记」：收件、送入 turn、实际处理
// 都在等待方登记之前完成，等待方只能靠登记时的快照/回执读回命中。
func lcWaitSetReplyProcessed(t *testing.T, ctx context.Context, receiver *TaskStore, requestID, taskID string) ProjectInboxReceipt {
	t.Helper()
	inbox := receiver.ProjectInbox()
	req := ProjectInboxRequest{
		RequestID: requestID,
		Scope:     ProjectInboxScope{RootID: "root-a", ProjectID: "proj-a", TaskID: taskID},
		Body:      "reply before waiter registration",
	}
	if _, _, err := inbox.Receive(ctx, req); err != nil {
		t.Fatalf("Receive before waiter: %v", err)
	}
	target := ProjectInboxTarget{RootID: "root-a", ProjectID: "proj-a", TaskID: taskID}
	if _, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: requestID, TurnID: "turn-reply-1", Target: target,
	}); err != nil || !transitioned {
		t.Fatalf("Consume before waiter: transitioned=%v err=%v", transitioned, err)
	}
	receipt, transitioned, err := inbox.ConfirmProcessed(ctx, ProjectInboxProcessRequest{
		RequestID: requestID, Evidence: "reply:sent-1",
	})
	if err != nil || !transitioned || receipt.State != ProjectInboxProcessed {
		t.Fatalf("ConfirmProcessed before waiter = %+v transitioned=%v err=%v", receipt, transitioned, err)
	}
	return receipt
}

func TestLCWaitSet(t *testing.T) {
	t.Run("reply before registration is not lost via receipt snapshot", lcWaitSetReplyBeforeRegister)
	t.Run("registration persists first then snapshot and backfills window", lcWaitSetPersistBeforeSnapshot)
	t.Run("snapshot error keeps persisted wait and retry recovers", lcWaitSetSnapshotErrorKeepsWait)
	t.Run("inbox receipt and delivery receipt observers reuse 3a", lcWaitSetReceiptSources)
	t.Run("source and run mismatch rejected without mutation", lcWaitSetSourceAndRunMismatch)
	t.Run("simultaneous completion writes single wakeup", lcWaitSetSimultaneous)
	t.Run("any mode and early exception settle immediately", lcWaitSetAnyMode)
	t.Run("all mode accumulates and duplicate versions dedupe", lcWaitSetAllModeAndDedupe)
	t.Run("pause records hits without wakeup until resume", lcWaitSetPauseAndResume)
	t.Run("short wait timeout and hit leave persistent wait intact", lcWaitSetShortWaitExit)
	t.Run("late cancel and late events do not change result", lcWaitSetLateCancelAndEvents)
	t.Run("all mode accumulates across store restart and wakeup persists", lcWaitSetRestart)
	t.Run("wakeup claim due retry and completion follow fake clock", lcWaitSetWakeupClaimAndDue)
	t.Run("wakeup recover and stale lease reclaim", lcWaitSetWakeupRecoverAndReclaim)
	t.Run("wakeup prune removes only terminal rows past cutoff", lcWaitSetWakeupPrune)
}

func lcWaitSetReplyBeforeRegister(t *testing.T) {
	ctx := context.Background()
	clock := newLCWaitSetClock()
	_, receiver := lcOpenMessagePair(t)
	receiver.now = clock.Now
	requestID := "req-wait-reply-1"
	lcWaitSetReplyProcessed(t, ctx, receiver, requestID, "task-wait-reply")

	// 等待方此时才登记，且来源收据早已 processed。
	wait, created, err := receiver.WaitSet().RegisterWait(ctx, lcWaitSetRegistration("wait-reply-before-reg", requestID))
	if err != nil || !created {
		t.Fatalf("RegisterWait = created=%v err=%v", created, err)
	}
	if wait.Status != ProjectWaitStatusSatisfied {
		t.Fatalf("wait status after reply-before-register = %q, want satisfied (lost wakeup)", wait.Status)
	}
	if wait.TriggerSourceKind != ProjectWaitSourceInboxReceipt || wait.TriggerSourceID != requestID {
		t.Fatalf("trigger = %q/%q, want inbox_receipt/%s", wait.TriggerSourceKind, wait.TriggerSourceID, requestID)
	}
	if wait.Cursor == "" {
		t.Fatalf("wait cursor is empty after snapshot observation")
	}
	if string(wait.Target) != string(lcWaitSetTarget("continue-after-reply")) {
		t.Fatalf("wait target = %s, want preserved next target", wait.Target)
	}
	wakeups, err := receiver.ProjectWait().ListWakeupsByWait(ctx, wait.WaitID)
	if err != nil {
		t.Fatalf("ListWakeupsByWait: %v", err)
	}
	if len(wakeups) != 1 || wakeups[0].Status != ProjectWaitWakeupPending ||
		wakeups[0].Outcome != ProjectWaitStatusSatisfied || wakeups[0].WaitID != wait.WaitID {
		t.Fatalf("wakeups = %+v, want one pending satisfied reference", wakeups)
	}
}

func TestLCWaitSetConflictingRegistration(t *testing.T) {
	ctx := context.Background()
	_, receiver := lcOpenMessagePair(t)
	ws := receiver.WaitSet()
	reg := lcWaitSetRegistration("same-id", "original")
	lcWaitSetReplyProcessed(t, ctx, receiver, "original", "task-1")
	if w, created, err := ws.RegisterWait(ctx, reg); err != nil || !created || w.Status != ProjectWaitStatusSatisfied {
		t.Fatalf("initial wait: created=%v status=%s err=%v", created, w.Status, err)
	}
	if w, created, err := ws.RegisterWait(ctx, reg); err != nil || created || w.Status != ProjectWaitStatusSatisfied {
		t.Fatalf("repeat after progress: created=%v status=%s err=%v", created, w.Status, err)
	}
	for _, change := range []func(*ProjectWaitRegistration){
		func(r *ProjectWaitRegistration) { r.ProjectID = "other" },
		func(r *ProjectWaitRegistration) { r.OwnerRef = "other" },
		func(r *ProjectWaitRegistration) { r.RunID = "other" },
		func(r *ProjectWaitRegistration) { r.Target = lcWaitSetTarget("other") },
		func(r *ProjectWaitRegistration) { r.Conditions[0].SourceID = "other" },
	} {
		other := lcWaitSetRegistration("same-id", "original")
		change(&other)
		w, created, err := ws.RegisterWait(ctx, other)
		if !errors.Is(err, ErrProjectWaitConflict) || created || w.WaitID != "" {
			t.Fatalf("conflicting request returned wait=%q created=%v err=%v", w.WaitID, created, err)
		}
	}
}
