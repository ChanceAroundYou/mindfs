package kanban

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func waitCutoverEventForTask(t *testing.T, f *coordinateCutoverFixture, taskID, eventID, status string) RouterEvent {
	t.Helper()
	var got RouterEvent
	waitForCondition(t, func() bool {
		got = f.eventByID(t, taskID, eventID)
		return got.Status == status
	})
	return got
}

// TestCoordinateEventTurnCutoverBackoff 验证冻结任务退避时不阻塞其它任务，
// 且大量退避事件不会占满消费批次限额造成饥饿。
func TestCoordinateEventTurnCutoverBackoff(t *testing.T) {
	t.Run("held_event_backs_off_without_blocking_other_task", func(t *testing.T) {
		f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
		f.router.legacyModelForTest = true
		f.seedTaskBinding()
		f.freeze(0)
		held := f.addEvent(t, RouterEvent{Kind: RouterEventTurnHeartbeat, TurnID: "held-a"})
		consumeCutoverEvents(t, f.router)
		waitRouterLaneIdle(t, f.router, "task-1", true)

		f.addTask(t, "task-2")
		f.setTaskStatus(t, "task-2", StatusPending)
		other := f.addEvent(t, RouterEvent{TaskID: "task-2", Kind: RouterEventTurnHeartbeat, TurnID: "other-b"})
		res := consumeCutoverEvents(t, f.router)
		if res.Enqueued != 1 {
			t.Fatalf("Enqueued = %d, want 1 (held event must stay backed off)", res.Enqueued)
		}
		waitRouterLaneIdle(t, f.router, "task-2", true)
		waitRouterLaneIdle(t, f.router, "task-1", true)

		if got := f.eventByID(t, "task-1", held.ID); got.Status != RouterEventPending {
			t.Fatalf("held event status = %q, want pending", got.Status)
		}
		if got := f.eventByID(t, "task-2", other.ID); got.Status != RouterEventDone {
			t.Fatalf("other task event status = %q (err=%q), want done", got.Status, got.LastError)
		}
		if calls := f.modelCalls(); calls != 1 {
			t.Fatalf("old model calls = %d, want only the other task's 1 call", calls)
		}
	})

	t.Run("many_held_events_do_not_starve_new_task", func(t *testing.T) {
		f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
		f.router.legacyModelForTest = true
		f.seedTaskBinding()
		f.freeze(0)
		const heldCount = routerCoordinateConsumeLimit + 5
		events := make([]RouterEvent, 0, heldCount)
		for i := 0; i < heldCount; i++ {
			events = append(events, f.addEvent(t, RouterEvent{
				Kind: RouterEventTurnHeartbeat, TurnID: fmt.Sprintf("held-%02d", i),
			}))
		}
		first := consumeCutoverEvents(t, f.router)
		if first.Enqueued != routerCoordinateConsumeLimit {
			t.Fatalf("first Enqueued = %d, want %d", first.Enqueued, routerCoordinateConsumeLimit)
		}
		waitRouterLaneIdle(t, f.router, "task-1", true)

		f.addTask(t, "task-2")
		f.setTaskStatus(t, "task-2", StatusPending)
		other := f.addEvent(t, RouterEvent{TaskID: "task-2", Kind: RouterEventTurnHeartbeat, TurnID: "new-task"})
		second := consumeCutoverEvents(t, f.router)
		if second.Enqueued != heldCount-routerCoordinateConsumeLimit+1 {
			t.Fatalf("second Enqueued = %d, want remaining held plus new task", second.Enqueued)
		}
		waitRouterLaneIdle(t, f.router, "task-1", true)
		waitRouterLaneIdle(t, f.router, "task-2", true)

		if got := f.eventByID(t, "task-2", other.ID); got.Status != RouterEventDone {
			t.Fatalf("new task event status = %q (err=%q), want done", got.Status, got.LastError)
		}
		for _, ev := range events {
			if got := f.eventByID(t, "task-1", ev.ID); got.Status != RouterEventPending {
				t.Fatalf("held event %s status = %q, want pending", ev.TurnID, got.Status)
			}
		}
		if calls := f.modelCalls(); calls != 1 {
			t.Fatalf("old model calls = %d, want 1 for the new task only", calls)
		}
	})
}

// TestRecoveryCoordinateCutoverHeldEventSurvivesRestart 验证接管退避中的事件
// 跨 Router 重启保持 pending，回退旧方并越过退避后只调用一次旧模型。
func TestRecoveryCoordinateCutoverHeldEventSurvivesRestart(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.router.legacyModelForTest = true
	f.seedTaskBinding()
	state := f.freeze(0)
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventTurnHeartbeat, TurnID: "restart-held"})
	consumeCutoverEvents(t, f.router)
	waitRouterLaneIdle(t, f.router, "task-1", true)
	if got := f.eventByID(t, "task-1", ev.ID); got.Status != RouterEventPending {
		t.Fatalf("before restart status = %q, want pending", got.Status)
	}

	fresh := f.restartRouter(t)
	if got := f.eventByID(t, "task-1", ev.ID); got.Status != RouterEventPending {
		t.Fatalf("after restart status = %q (err=%q), want pending",
			got.Status, got.LastError)
	}
	if calls := f.modelCalls(); calls != 0 {
		t.Fatalf("old model calls after restart = %d, want 0 while frozen", calls)
	}

	rolled := f.rollbackLegacy(state.Generation)
	if rolled.Owner != ProjectCutoverSideLegacy || rolled.Phase != ProjectCutoverPhaseActive {
		t.Fatalf("rollback state = %+v", rolled)
	}
	if _, err := f.store.db.ExecContext(context.Background(),
		`UPDATE router_events SET updated_at = ? WHERE id = ?`,
		time.Now().UTC().Add(-time.Minute).Format(routerTimeLayout), ev.ID); err != nil {
		t.Fatalf("expire hold backoff: %v", err)
	}
	consumeCutoverEvents(t, fresh)
	waitCutoverEvent(t, f, ev.ID, RouterEventDone)
	if calls := f.modelCalls(); calls != 1 {
		t.Fatalf("old model calls after rollback = %d, want 1", calls)
	}
	if res := consumeCutoverEvents(t, fresh); res.Enqueued != 0 {
		t.Fatalf("replayed event enqueued again: %+v", res)
	}
	if calls := f.modelCalls(); calls != 1 {
		t.Fatalf("old model calls after replay = %d, want 1", calls)
	}
}
