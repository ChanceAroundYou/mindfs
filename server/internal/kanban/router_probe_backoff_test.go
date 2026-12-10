package kanban

import (
	"context"
	"testing"
	"time"
)

// routerProbe 退避的验收：同一中断第一次照常投影，之后按下一次核查时间
// 逐步拉长；核查计划写进库，重启后不能回到基础间隔。

func countEventsOfKind(events []RouterEvent, kind RouterEventKind) int {
	n := 0
	for _, ev := range events {
		if ev.Kind == kind {
			n++
		}
	}
	return n
}

func TestTaskHealthStallBackoffGrowsAndSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f := newTaskHealthFixture(t, "task-backoff", StatusRunning, "sess-backoff")
	f.insertRunningReply(t, "act-backoff", "sess-backoff", now.Add(-30*time.Minute))
	// 水位停在 12 分钟前：回合在飞，但没有新输出。
	f.svc.NoteSessionTurnOutput(ctx, f.rootID, "sess-backoff", now.Add(-12*time.Minute))

	stalled := func(at time.Time) int {
		t.Helper()
		if _, err := f.svc.taskHealthSweep(ctx, f.rootID, at); err != nil {
			t.Fatalf("taskHealthSweep %s: %v", at, err)
		}
		return countEventsOfKind(f.events(t), RouterEventTurnStalled)
	}

	if got := stalled(now); got != 1 {
		t.Fatalf("first sweep stalled events = %d, want 1", got)
	}
	if got := stalled(now.Add(time.Minute)); got != 1 {
		t.Fatalf("sweep inside the first backoff window = %d, want 1", got)
	}
	if got := stalled(now.Add(6 * time.Minute)); got != 2 {
		t.Fatalf("sweep at the first next-check = %d, want 2", got)
	}
	// 第二次间隔拉长到 10 分钟：11 分钟时还不该再报。
	if got := stalled(now.Add(11 * time.Minute)); got != 2 {
		t.Fatalf("sweep inside the second backoff window = %d, want 2", got)
	}
	if got := stalled(now.Add(16 * time.Minute)); got != 3 {
		t.Fatalf("sweep at the second next-check = %d, want 3", got)
	}

	// 新 Service 共享同一个库 = 进程重启。第三次的 next-check 还没到，
	// 重启不能把退避重置回基础间隔。
	svc2 := NewService(testRoots{root: f.root})
	store2, err := svc2.taskStore(f.rootID)
	if err != nil {
		t.Fatalf("restart task store: %v", err)
	}
	t.Cleanup(func() { _ = store2.Close() })
	if _, err := svc2.taskHealthSweep(ctx, f.rootID, now.Add(17*time.Minute)); err != nil {
		t.Fatalf("taskHealthSweep after restart: %v", err)
	}
	events, err := NewRouterStore(f.store.db).ListEventsByTask(ctx, "task-backoff")
	if err != nil {
		t.Fatalf("ListEventsByTask: %v", err)
	}
	if got := countEventsOfKind(events, RouterEventTurnStalled); got != 3 {
		t.Fatalf("stalled events after restart = %d, want 3 (backoff must persist)", got)
	}
}

func TestDirectStalledBackoffGrowsAndSurvivesRestart(t *testing.T) {
	f, now := directStalledFixture(t, RouterSupervisionOn)

	count := func(at time.Time) int {
		t.Helper()
		return countEventsOfKind(f.scan(t, at).Produced, RouterEventDirectStalled)
	}

	// 首次仍然要两次空闲观测。
	if got := count(now); got != 0 {
		t.Fatalf("first observation produced %d direct_stalled, want 0", got)
	}
	if got := count(now.Add(31 * time.Second)); got != 1 {
		t.Fatalf("second observation produced %d direct_stalled, want 1", got)
	}
	if got := count(now.Add(time.Minute)); got != 0 {
		t.Fatalf("scan inside the first backoff window produced %d, want 0", got)
	}
	if got := count(now.Add(6 * time.Minute)); got != 1 {
		t.Fatalf("scan at the first next-check produced %d, want 1", got)
	}
	if got := count(now.Add(11 * time.Minute)); got != 0 {
		t.Fatalf("scan inside the second backoff window produced %d, want 0", got)
	}
	if got := count(now.Add(16 * time.Minute)); got != 1 {
		t.Fatalf("scan at the second next-check produced %d, want 1", got)
	}

	svc2 := NewService(testRoots{root: f.root})
	svc2.SetSessionRunningProbe(func(key string) bool { return key == "sess-busy" })
	store2, err := svc2.taskStore(f.root.ID)
	if err != nil {
		t.Fatalf("restart task store: %v", err)
	}
	t.Cleanup(func() { _ = store2.Close() })
	res, err := svc2.ScanRouterEventSources(context.Background(), f.root.ID, now.Add(17*time.Minute))
	if err != nil {
		t.Fatalf("ScanRouterEventSources after restart: %v", err)
	}
	if got := countEventsOfKind(res.Produced, RouterEventDirectStalled); got != 0 {
		t.Fatalf("direct_stalled after restart = %d, want 0 (backoff must persist)", got)
	}
}
