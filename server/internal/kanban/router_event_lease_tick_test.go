package kanban

import (
	"context"
	"testing"
	"time"
)

// 领取租约必须接在循环里，否则 ReclaimStaleEvents 只是个没人调的方法 ——
// 与它要修的「事件永久 claimed」是同一个症状。这里直接打一拍 coordinateTick。

func TestCoordinatorTickReclaimsStaleClaims(t *testing.T) {
	ctx := context.Background()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventRunSettled, TurnID: "lease-tick", UserActivityID: f.addUserActivity(t, "uact-lease")})
	if _, err := f.events.ClaimEvent(ctx, ev.ID, "worker-stuck"); err != nil {
		t.Fatalf("claim: %v", err)
	}
	old := time.Now().UTC().Add(-2 * routerEventClaimLease).Format(routerTimeLayout)
	if _, err := f.store.db.ExecContext(ctx, `UPDATE router_events SET claimed_at = ? WHERE id = ?`, old, ev.ID); err != nil {
		t.Fatalf("backdate claim: %v", err)
	}

	f.router.coordinateTick()

	// 回收后任务 lane 会异步重新领取；只有实际消费完成才能证明旧租约已解除。
	f.waitEvent(t, ev.ID, RouterEventDone)
}

// 反例：租约内的事件不许被这一拍抢走（否则会把正常回合的事件重复投递）。
func TestCoordinatorTickLeavesFreshClaims(t *testing.T) {
	ctx := context.Background()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventRunSettled, TurnID: "lease-fresh", UserActivityID: "uact-fresh"})
	if _, err := f.events.ClaimEvent(ctx, ev.ID, "worker-alive"); err != nil {
		t.Fatalf("claim: %v", err)
	}

	f.router.reclaimStaleEventClaims(ctx, time.Now().UTC())

	got, err := f.events.eventStatus(ctx, ev.ID)
	if err != nil {
		t.Fatalf("eventStatus: %v", err)
	}
	if got != RouterEventClaimed {
		t.Fatalf("新鲜领取被收回：status = %q", got)
	}
}

func TestScheduledCheckDueAndReplay(t *testing.T) {
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	ctx := context.Background()
	env := routerToolEnv{store: f.store, brief: &SituationBrief{Task: RouterBriefTask{ID: "task-1", RootID: f.root.ID}}}
	due := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	for range 2 {
		if _, err := env.scheduleCheckTool().Handler(ctx, []byte(`{"at":"`+due.Format(time.RFC3339)+`","reason":"check results"}`)); err != nil {
			t.Fatal(err)
		}
	}
	var id string
	var n int
	if err := f.store.db.QueryRow(`SELECT count(*),min(id) FROM router_events WHERE kind='scheduled_check'`).Scan(&n, &id); err != nil || n != 1 {
		t.Fatalf("appointments=%d err=%v", n, err)
	}
	if ok, err := f.events.ClaimEvent(ctx, id, "early"); ok || err != nil {
		t.Fatalf("early claim=%v err=%v", ok, err)
	}
	pending, err := f.events.ListPendingEvents(ctx, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("premature=%d err=%v", len(pending), err)
	}
	if _, err := f.store.db.Exec(`UPDATE router_events SET payload_json=json_set(payload_json,'$.due',?) WHERE id=?`, time.Now().Unix()-1, id); err != nil {
		t.Fatal(err)
	}
	f.router.coordinateTick()
	defer func() { ev := f.eventByID(t, "task-1", id); t.Log(ev.Status, ev.LastError, ev.Attempt) }()
	f.waitEvent(t, id, RouterEventDone)
}

func TestScheduledCheckSkipsCompletedTask(t *testing.T) {
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventScheduledCheck, TurnID: "due-terminal", PayloadJSON: `{"due":1,"excerpt":"check"}`})
	f.setTaskStatus(t, "task-1", StatusSuccess)
	f.router.coordinateTick()
	f.waitEvent(t, ev.ID, RouterEventSkipped)
}
