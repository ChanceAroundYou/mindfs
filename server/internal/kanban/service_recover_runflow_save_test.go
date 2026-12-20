package kanban

import (
	"context"
	"strings"
	"testing"
)

// M-1（终审补修）：resolveRunflowSave 先原子 claim（waiting_user → running）再做
// SaveWorkflow 与收尾；进程重启把决议 goroutine 带走后，卡片永远停在 running。
// 启动结算按 payload 分两路：已有 SavedWorkflowID 幂等补显收成 completed，
// 没有则收成 failed 并让用户重新发起；重复结算不动已收的卡。

func TestSettleStuckRunflowSaveCardWithoutSaveMarksFailed(t *testing.T) {
	store, svc, task, workflows := newRunflowSaveFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)

	act, err := activity.RequestWorkflowSave(ctx, task, "dec-save-crash", "", 0)
	if err != nil {
		t.Fatalf("RequestWorkflowSave: %v", err)
	}
	// 模拟 claim 成功后进程重启：卡片停在 running，无人收尾。
	acts := NewActivityStore(store.db)
	claimed, err := acts.UpdateStatusFrom(ctx, act.ID, ActivityStatusWaitingUser, ActivityStatusRunning, nil)
	if err != nil || !claimed {
		t.Fatalf("claim card: changed=%v err=%v", claimed, err)
	}

	svc.settleStuckRunflowSaveCards(ctx, store)

	stored, err := acts.Get(ctx, act.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if stored.Status != ActivityStatusFailed {
		t.Fatalf("card status = %q, want failed", stored.Status)
	}
	if !strings.Contains(stored.Body, "重新发起") {
		t.Fatalf("card body = %q, want a re-request note", stored.Body)
	}
	if n := workflowCatalogCount(t, workflows); n != 0 {
		t.Fatalf("settle created %d workflows, want 0", n)
	}

	// 幂等：再结算一次，已收的卡不动。
	svc.settleStuckRunflowSaveCards(ctx, store)
	again, err := acts.Get(ctx, act.ID)
	if err != nil {
		t.Fatalf("Get after second settle: %v", err)
	}
	if again.Status != ActivityStatusFailed {
		t.Fatalf("card status after second settle = %q, want failed", again.Status)
	}
}

func TestSettleStuckRunflowSaveCardWithSavedWorkflowCompletes(t *testing.T) {
	store, svc, task, workflows := newRunflowSaveFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)

	act, err := activity.RequestWorkflowSave(ctx, task, "dec-save-done", "", 0)
	if err != nil {
		t.Fatalf("RequestWorkflowSave: %v", err)
	}
	decided, err := svc.ResolveWorkflowPublish(ctx, task.RootID, task.ID, act.ID, "approve", "")
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	savedID := decodeSaveCard(t, decided).Request.SavedWorkflowID
	if savedID == "" {
		t.Fatal("approved card records no saved workflow id")
	}
	if n := workflowCatalogCount(t, workflows); n != 1 {
		t.Fatalf("approval created %d workflows, want 1", n)
	}
	// 模拟 SaveWorkflow 落盘、payload 已回写、收尾前重启：状态强行回 running，
	// payload 里的 SavedWorkflowID 保留。
	acts := NewActivityStore(store.db)
	if err := acts.UpdateStatus(ctx, act.ID, ActivityStatusRunning, nil); err != nil {
		t.Fatalf("force running: %v", err)
	}

	svc.settleStuckRunflowSaveCards(ctx, store)

	stored, err := acts.Get(ctx, act.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if stored.Status != ActivityStatusCompleted {
		t.Fatalf("card status = %q, want completed", stored.Status)
	}
	if !strings.Contains(stored.Body, savedID) {
		t.Fatalf("card body = %q, want it to reference saved workflow %q", stored.Body, savedID)
	}
	if n := workflowCatalogCount(t, workflows); n != 1 {
		t.Fatalf("settle created %d workflows total, want still 1", n)
	}
}
