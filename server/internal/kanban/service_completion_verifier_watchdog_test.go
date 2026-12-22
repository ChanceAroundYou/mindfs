package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestVerifierRestartReconcilesBlocked：重启把停在 verifying 的行收口成
// blocked，并留一条可见说明，不留静默悬挂。
func TestVerifierRestartReconcilesBlocked(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	must(t, f.store.UpsertTaskCompletion(ctx, TaskCompletion{
		TaskID:      f.task.ID,
		RunID:       f.run.ID,
		Status:      CompletionStatusVerifying,
		VerifierKey: "verify-" + f.run.ID + "-abc12345",
		DecisionID:  "dec-interrupted",
	}), "UpsertTaskCompletion")

	if _, err := f.svc.RecoverOnStartupForRoot(ctx, f.root.ID, nil); err != nil {
		t.Fatalf("RecoverOnStartupForRoot: %v", err)
	}

	completion := completionRecord(t, f)
	if completion.Status != CompletionStatusBlocked {
		t.Fatalf("completion status = %q, want blocked after restart", completion.Status)
	}
	notices := completionNoticeEvents(t, f, "completion-verifier-interrupted:")
	if len(notices) != 1 || !strings.Contains(completionNoticeBody(t, notices[0]), "复核被重启打断") {
		t.Fatalf("interrupted notice = %+v, want a visible explanation", notices)
	}
}

// TestVerifierWatchdogSettlesAbandonedRow：运行期看门狗要把「早已无人收口」
// 的 verifying 行收成 blocked 并 park，而不是等下一次进程重启。
func TestVerifierWatchdogSettlesAbandonedRow(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	must(t, f.store.UpsertTaskCompletion(ctx, TaskCompletion{
		TaskID:     f.task.ID,
		RunID:      f.run.ID,
		Status:     CompletionStatusVerifying,
		DecisionID: "dec-watchdog",
		UpdatedAt:  time.Now().UTC().Add(-completionVerifierStaleAfter - time.Minute),
	}), "seed stale verifying")

	if n := f.svc.SweepStaleCompletionVerifications(ctx); n != 1 {
		t.Fatalf("watchdog settled = %d, want 1", n)
	}
	if got := completionRecord(t, f).Status; got != CompletionStatusBlocked {
		t.Fatalf("completion status = %q, want blocked", got)
	}
	if notices := completionNoticeEvents(t, f, "completion-verifier-timeout:"); len(notices) != 1 {
		t.Fatalf("timeout 通知 = %d, want 1", len(notices))
	}
	task, err := f.store.GetTask(ctx, f.task.ID)
	must(t, err, "GetTask")
	if task.Status != StatusPending {
		t.Fatalf("task status = %q, want %q", task.Status, StatusPending)
	}
}

// 刚开始的复核不能被看门狗误杀。
func TestVerifierWatchdogLeavesFreshRowAlone(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	must(t, f.store.UpsertTaskCompletion(ctx, TaskCompletion{
		TaskID:     f.task.ID,
		RunID:      f.run.ID,
		Status:     CompletionStatusVerifying,
		DecisionID: "dec-fresh",
		UpdatedAt:  time.Now().UTC(),
	}), "seed fresh verifying")

	if n := f.svc.SweepStaleCompletionVerifications(ctx); n != 0 {
		t.Fatalf("watchdog settled = %d, want 0（刚起的复核被误杀）", n)
	}
	if got := completionRecord(t, f).Status; got != CompletionStatusVerifying {
		t.Fatalf("completion status = %q, want verifying", got)
	}
}

// TestVerifierRestartDistinguishesTimeoutFromInterrupt：重启对账要区分
// 「刚被重启打断」与「重启前就已经超时无人收口」。2026-11-25 现场是后者，
// 却被写成了「复核被重启打断」，把 27 分钟前的失败归因到重启。
func TestVerifierRestartDistinguishesTimeoutFromInterrupt(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	must(t, f.store.UpsertTaskCompletion(ctx, TaskCompletion{
		TaskID:     f.task.ID,
		RunID:      f.run.ID,
		Status:     CompletionStatusVerifying,
		DecisionID: "dec-stale-restart",
		UpdatedAt:  time.Now().UTC().Add(-completionVerifierStaleAfter - time.Minute),
	}), "seed stale verifying")

	if _, err := f.svc.RecoverOnStartupForRoot(ctx, f.root.ID, nil); err != nil {
		t.Fatalf("RecoverOnStartupForRoot: %v", err)
	}
	notices := completionNoticeEvents(t, f, "completion-verifier-timeout:")
	if len(notices) != 1 {
		t.Fatalf("timeout 通知 = %d, want 1", len(notices))
	}
	if !strings.Contains(completionNoticeBody(t, notices[0]), "早已超时未收口") {
		t.Fatalf("正文 = %q，仍把超时归因成重启", completionNoticeBody(t, notices[0]))
	}
	if interrupted := completionNoticeEvents(t, f, "completion-verifier-interrupted:"); len(interrupted) != 0 {
		t.Fatalf("不该再写 interrupted 通知：%+v", interrupted)
	}
}
