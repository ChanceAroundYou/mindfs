package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func lcWaitSetCreateWakeup(
	t *testing.T,
	ctx context.Context,
	ws *WaitSet,
	store *TaskStore,
	waitID, sourceID string,
) ProjectWaitWakeup {
	t.Helper()
	reg := lcWaitSetExternalRegistration(waitID, "any",
		lcWaitSetExternalCond("cond-job", sourceID))
	wait, _, err := ws.RegisterWait(ctx, reg)
	if err != nil {
		t.Fatalf("register %s: %v", waitID, err)
	}
	hit, applied, err := ws.ObserveSource(ctx, wait.WaitID, "cond-job",
		lcWaitSetExternalObs(sourceID, "v1", ProjectWaitObservationSatisfied))
	if err != nil || !applied || hit.Status != ProjectWaitStatusSatisfied {
		t.Fatalf("settle %s = %+v applied=%v err=%v", waitID, hit, applied, err)
	}
	wakeups, err := store.ProjectWait().ListWakeupsByWait(ctx, wait.WaitID)
	if err != nil || len(wakeups) != 1 {
		t.Fatalf("wakeups for %s = %+v err=%v, want 1", waitID, wakeups, err)
	}
	return wakeups[0]
}

func lcWaitSetWakeupClaimAndDue(t *testing.T) {
	ctx := context.Background()
	clock := newLCWaitSetClock()
	_, store := lcOpenMessagePair(t)
	store.now = clock.Now
	ws := store.WaitSet()
	w1 := lcWaitSetCreateWakeup(t, ctx, ws, store, "wait-life-1", "job-life-1")
	w2 := lcWaitSetCreateWakeup(t, ctx, ws, store, "wait-life-2", "job-life-2")

	// 将第二条引用的到期时间推迟，模拟延后投递；其余字段仍与同事务结算记录一致。
	due := formatProjectWaitTime(clock.Now().Add(time.Minute))
	if _, err := store.db.Exec(`UPDATE project_wait_wakeups SET due_at = ? WHERE wakeup_id = ?`,
		due, w2.WakeupID); err != nil {
		t.Fatalf("schedule w2 due: %v", err)
	}
	pending, err := store.ProjectWait().ListPendingWakeups(ctx, time.Time{}, 10)
	if err != nil || len(pending) != 1 || pending[0].WakeupID != w1.WakeupID {
		t.Fatalf("pending at T0 = %+v err=%v, want only w1", pending, err)
	}
	if claimed, err := store.ProjectWait().ClaimWakeup(ctx, w2.WakeupID, "early-worker"); err != nil || claimed {
		t.Fatalf("claim before due = claimed=%v err=%v, want false/nil", claimed, err)
	}
	if err := store.ProjectWait().CompleteWakeup(ctx, w2.WakeupID, ProjectWaitWakeupDone, ""); err == nil ||
		!strings.Contains(err.Error(), "must be claimed") {
		t.Fatalf("complete pending wakeup err = %v, want must-be-claimed", err)
	}
	claimed, err := store.ProjectWait().ClaimWakeup(ctx, w1.WakeupID, "worker-1")
	if err != nil || !claimed {
		t.Fatalf("ClaimWakeup w1 = claimed=%v err=%v", claimed, err)
	}
	if again, err := store.ProjectWait().ClaimWakeup(ctx, w1.WakeupID, "worker-2"); err != nil || again {
		t.Fatalf("second claim w1 = claimed=%v err=%v, want false/nil", again, err)
	}
	got, err := store.ProjectWait().GetWakeup(ctx, w1.WakeupID)
	if err != nil || got.Status != ProjectWaitWakeupClaimed || got.ClaimedBy != "worker-1" ||
		got.ClaimedAt == "" || got.Attempts != 0 {
		t.Fatalf("claimed w1 = %+v err=%v", got, err)
	}
	if err := store.ProjectWait().CompleteWakeup(ctx, w1.WakeupID, ProjectWaitWakeupDone, ""); err != nil {
		t.Fatalf("CompleteWakeup w1 done: %v", err)
	}
	got, err = store.ProjectWait().GetWakeup(ctx, w1.WakeupID)
	if err != nil || got.Status != ProjectWaitWakeupDone || got.CompletedAt == "" {
		t.Fatalf("done w1 = %+v err=%v", got, err)
	}
	if err := store.ProjectWait().CompleteWakeup(ctx, w1.WakeupID, ProjectWaitWakeupDone, ""); err == nil ||
		!strings.Contains(err.Error(), "already done") {
		t.Fatalf("second complete w1 err = %v, want already done", err)
	}
	if err := store.ProjectWait().CompleteWakeup(ctx, w1.WakeupID, ProjectWaitWakeupPending, ""); err == nil {
		t.Fatalf("complete to pending should be rejected")
	}
	if _, err := store.ProjectWait().ClaimWakeup(ctx, "missing-wakeup", "worker"); !errors.Is(err, ErrProjectWaitWakeupNotFound) {
		t.Fatalf("claim missing wakeup err = %v, want not found", err)
	}

	// 到期后 w2 才能领取；重试清租约并累计 attempts，随后可终态失败。
	clock.Advance(59 * time.Second)
	if claimed, err := store.ProjectWait().ClaimWakeup(ctx, w2.WakeupID, "worker-2"); err != nil || claimed {
		t.Fatalf("claim 1s before due = claimed=%v err=%v, want false", claimed, err)
	}
	clock.Advance(time.Second)
	if claimed, err := store.ProjectWait().ClaimWakeup(ctx, w2.WakeupID, "worker-2"); err != nil || !claimed {
		t.Fatalf("claim at due = claimed=%v err=%v, want true", claimed, err)
	}
	if retried, err := store.ProjectWait().RetryWakeup(ctx, w2.WakeupID, "transient send failure"); err != nil || !retried {
		t.Fatalf("RetryWakeup = retried=%v err=%v", retried, err)
	}
	got, err = store.ProjectWait().GetWakeup(ctx, w2.WakeupID)
	if err != nil || got.Status != ProjectWaitWakeupPending || got.Attempts != 1 ||
		got.ClaimedBy != "" || got.ClaimedAt != "" || got.LastError != "transient send failure" {
		t.Fatalf("retried w2 = %+v err=%v", got, err)
	}
	if claimed, err := store.ProjectWait().ClaimWakeup(ctx, w2.WakeupID, "worker-3"); err != nil || !claimed {
		t.Fatalf("reclaim w2 = claimed=%v err=%v", claimed, err)
	}
	if err := store.ProjectWait().CompleteWakeup(ctx, w2.WakeupID, ProjectWaitWakeupFailed, "permanent failure"); err != nil {
		t.Fatalf("complete w2 failed: %v", err)
	}
	got, err = store.ProjectWait().GetWakeup(ctx, w2.WakeupID)
	if err != nil || got.Status != ProjectWaitWakeupFailed || got.Attempts != 1 || got.LastError != "permanent failure" {
		t.Fatalf("failed w2 = %+v err=%v", got, err)
	}
	if retried, err := store.ProjectWait().RetryWakeup(ctx, w2.WakeupID, "late retry"); err != nil || retried {
		t.Fatalf("retry terminal wakeup = retried=%v err=%v, want false", retried, err)
	}
	if pending, err := store.ProjectWait().ListPendingWakeups(ctx, time.Time{}, 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending after terminal = %+v err=%v, want none", pending, err)
	}
}

func lcWaitSetWakeupRecoverAndReclaim(t *testing.T) {
	ctx := context.Background()
	clock := newLCWaitSetClock()
	t0 := clock.Now()
	_, store := lcOpenMessagePair(t)
	store.now = clock.Now
	ws := store.WaitSet()
	stale := lcWaitSetCreateWakeup(t, ctx, ws, store, "wait-reclaim-stale", "job-reclaim-stale")
	done := lcWaitSetCreateWakeup(t, ctx, ws, store, "wait-reclaim-done", "job-reclaim-done")
	if claimed, err := store.ProjectWait().ClaimWakeup(ctx, stale.WakeupID, "old-worker"); err != nil || !claimed {
		t.Fatalf("claim stale = claimed=%v err=%v", claimed, err)
	}
	if claimed, err := store.ProjectWait().ClaimWakeup(ctx, done.WakeupID, "done-worker"); err != nil || !claimed {
		t.Fatalf("claim done = claimed=%v err=%v", claimed, err)
	}
	if err := store.ProjectWait().CompleteWakeup(ctx, done.WakeupID, ProjectWaitWakeupDone, ""); err != nil {
		t.Fatalf("complete done: %v", err)
	}
	clock.Advance(time.Minute)
	fresh := lcWaitSetCreateWakeup(t, ctx, ws, store, "wait-reclaim-fresh", "job-reclaim-fresh")
	if claimed, err := store.ProjectWait().ClaimWakeup(ctx, fresh.WakeupID, "fresh-worker"); err != nil || !claimed {
		t.Fatalf("claim fresh = claimed=%v err=%v", claimed, err)
	}

	// 租约早于 before 的 stale 被打回 pending；刚领取的 fresh 和 done 不动。
	n, err := store.ProjectWait().ReclaimStaleWakeups(ctx, t0.Add(30*time.Second), "lease expired")
	if err != nil || n != 1 {
		t.Fatalf("ReclaimStaleWakeups = n=%d err=%v, want 1", n, err)
	}
	got, err := store.ProjectWait().GetWakeup(ctx, stale.WakeupID)
	if err != nil || got.Status != ProjectWaitWakeupPending || got.ClaimedBy != "" || got.ClaimedAt != "" ||
		got.LastError != "lease expired (claimed by old-worker)" {
		t.Fatalf("stale after reclaim = %+v err=%v", got, err)
	}
	got, err = store.ProjectWait().GetWakeup(ctx, fresh.WakeupID)
	if err != nil || got.Status != ProjectWaitWakeupClaimed || got.ClaimedBy != "fresh-worker" {
		t.Fatalf("fresh after reclaim = %+v err=%v, must stay claimed", got, err)
	}
	got, err = store.ProjectWait().GetWakeup(ctx, done.WakeupID)
	if err != nil || got.Status != ProjectWaitWakeupDone {
		t.Fatalf("done after reclaim = %+v err=%v, must stay done", got, err)
	}
	if n, err := store.ProjectWait().ReclaimStaleWakeups(ctx, t0.Add(30*time.Second), "lease expired"); err != nil || n != 0 {
		t.Fatalf("second reclaim = n=%d err=%v, want 0", n, err)
	}
	if claimed, err := store.ProjectWait().ClaimWakeup(ctx, stale.WakeupID, "new-worker"); err != nil || !claimed {
		t.Fatalf("reclaim stale by new worker = claimed=%v err=%v", claimed, err)
	}

	// 启动恢复把所有 claimed 行退回 pending（保留领取者于 last_error），不复活终态。
	n, err = store.ProjectWait().RecoverClaimedWakeups(ctx, "startup reconcile")
	if err != nil || n != 2 {
		t.Fatalf("RecoverClaimedWakeups = n=%d err=%v, want 2", n, err)
	}
	got, err = store.ProjectWait().GetWakeup(ctx, stale.WakeupID)
	if err != nil || got.Status != ProjectWaitWakeupPending || got.ClaimedBy != "" ||
		!strings.Contains(got.LastError, "startup reconcile") ||
		!strings.Contains(got.LastError, "new-worker") {
		t.Fatalf("stale after recover = %+v err=%v", got, err)
	}
	got, err = store.ProjectWait().GetWakeup(ctx, fresh.WakeupID)
	if err != nil || got.Status != ProjectWaitWakeupPending ||
		!strings.Contains(got.LastError, "fresh-worker") {
		t.Fatalf("fresh after recover = %+v err=%v", got, err)
	}
	got, err = store.ProjectWait().GetWakeup(ctx, done.WakeupID)
	if err != nil || got.Status != ProjectWaitWakeupDone {
		t.Fatalf("done after recover = %+v err=%v, must stay done", got, err)
	}
	if n, err := store.ProjectWait().RecoverClaimedWakeups(ctx, "again"); err != nil || n != 0 {
		t.Fatalf("second recover = n=%d err=%v, want 0", n, err)
	}
	if n, err := store.ProjectWait().ReclaimStaleWakeups(ctx, clock.Now().Add(10*time.Minute), "late"); err != nil || n != 0 {
		t.Fatalf("reclaim with future cutoff = n=%d err=%v, want 0", n, err)
	}
	pending, err := store.ProjectWait().ListPendingWakeups(ctx, time.Time{}, 10)
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending after recover = %+v err=%v, want stale+fresh", pending, err)
	}
}

func lcWaitSetWakeupPrune(t *testing.T) {
	ctx := context.Background()
	clock := newLCWaitSetClock()
	_, store := lcOpenMessagePair(t)
	store.now = clock.Now
	ws := store.WaitSet()
	pending := lcWaitSetCreateWakeup(t, ctx, ws, store, "wait-prune-pending", "job-prune-pending")
	claimed := lcWaitSetCreateWakeup(t, ctx, ws, store, "wait-prune-claimed", "job-prune-claimed")
	if ok, err := store.ProjectWait().ClaimWakeup(ctx, claimed.WakeupID, "prune-worker"); err != nil || !ok {
		t.Fatalf("claim prune wakeup = %v err=%v", ok, err)
	}
	terminals := make([]ProjectWaitWakeup, 0, 3)
	for i, status := range []ProjectWaitWakeupStatus{
		ProjectWaitWakeupDone, ProjectWaitWakeupFailed, ProjectWaitWakeupCancelled,
	} {
		w := lcWaitSetCreateWakeup(t, ctx, ws, store,
			"wait-prune-terminal-"+string(status), "job-prune-terminal-"+string(rune('a'+i)))
		if ok, err := store.ProjectWait().ClaimWakeup(ctx, w.WakeupID, "terminal-worker"); err != nil || !ok {
			t.Fatalf("claim terminal %s = %v err=%v", status, ok, err)
		}
		if err := store.ProjectWait().CompleteWakeup(ctx, w.WakeupID, status, ""); err != nil {
			t.Fatalf("complete %s: %v", status, err)
		}
		terminals = append(terminals, w)
	}
	_ = terminals
	cutoff := clock.Now().Add(time.Hour)
	n, err := store.ProjectWait().PruneWakeups(ctx, cutoff, 2)
	if err != nil || n != 2 {
		t.Fatalf("PruneWakeups limited = n=%d err=%v, want 2", n, err)
	}
	var remainingTerminal int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM project_wait_wakeups
WHERE status IN ('done','failed','cancelled')`).Scan(&remainingTerminal); err != nil {
		t.Fatalf("count remaining terminal: %v", err)
	}
	if remainingTerminal != 1 {
		t.Fatalf("remaining terminal after limit=2 = %d, want 1", remainingTerminal)
	}
	gotPending, err := store.ProjectWait().GetWakeup(ctx, pending.WakeupID)
	if err != nil || gotPending.Status != ProjectWaitWakeupPending {
		t.Fatalf("pending wakeup after prune = %+v err=%v, must survive", gotPending, err)
	}
	gotClaimed, err := store.ProjectWait().GetWakeup(ctx, claimed.WakeupID)
	if err != nil || gotClaimed.Status != ProjectWaitWakeupClaimed {
		t.Fatalf("claimed wakeup after prune = %+v err=%v, must survive", gotClaimed, err)
	}
	n, err = store.ProjectWait().PruneWakeups(ctx, cutoff, 0)
	if err != nil || n != 1 {
		t.Fatalf("PruneWakeups remaining = n=%d err=%v, want 1", n, err)
	}
	if n, err := store.ProjectWait().PruneWakeups(ctx, cutoff, 10); err != nil || n != 0 {
		t.Fatalf("PruneWakeups empty = n=%d err=%v, want 0", n, err)
	}
	if _, err := store.ProjectWait().GetWakeup(ctx, pending.WakeupID); err != nil {
		t.Fatalf("pending wakeup missing after final prune: %v", err)
	}
	if _, err := store.ProjectWait().GetWakeup(ctx, claimed.WakeupID); err != nil {
		t.Fatalf("claimed wakeup missing after final prune: %v", err)
	}
}
