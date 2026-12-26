package kanban

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// 生产环境按设备共库。测试默认按目录分库，这里让第二个根以自己的连接打开同一测试库。
func sharedCoordinateSibling(t *testing.T, f *coordinateFixture) *RouterService {
	t.Helper()
	other := fs.NewRootInfo("other", "other", t.TempDir())
	path, err := taskDBPath(f.root)
	must(t, err, "test database path")
	db, err := sql.Open("sqlite", taskDBDSN(path))
	must(t, err, "second connection")
	t.Cleanup(func() { _ = db.Close() })
	f.svc.mu.Lock()
	f.svc.stores[other.ID] = &TaskStore{root: other, db: db, now: time.Now}
	f.svc.mu.Unlock()
	sibling := f.svc.RouterServiceForRoot(other.ID)
	sibling.Close()
	waitForCondition(t, func() bool { return !sibling.coordinateLoopActive() })
	t.Cleanup(func() { waitRouterLaneIdle(t, sibling, "task-1", false) })
	return sibling
}

func TestLCSharedRootSettlement(t *testing.T) {
	ctx := context.Background()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	sibling := sharedCoordinateSibling(t, f)
	f.agent.calls = []scriptedRouterCall{{tool: "router_message_user", args: map[string]any{"body": "通知已发送"}}, {tool: "router_complete_task", args: map[string]any{"summary": "已成功发送通知", "reason": "执行正常"}}}
	run := &Runflow{ID: "run-1", TaskID: "task-1", Version: "wf:v1", Revision: 2, Graph: wfDef(wfNode("notify-1", NodeKindNotify)), TriggeredBy: WorkflowTriggeredByUser, ActivityID: "uact-run-1", NodeStates: map[string]string{"notify-1": RunflowNodeSuccess}}
	must(t, f.store.CreateRunflowAndSetEngine(ctx, run), "run")
	f.markOwned(t, "task-1", "run-1", "decision-1")
	f.setTaskStatus(t, "task-1", StatusPending)
	now := time.Now().UTC()
	res := f.scan(t, now)
	if len(res.Produced) != 1 || res.Produced[0].Kind != RouterEventRunSettled {
		t.Fatalf("produced: %+v", res.Produced)
	}
	ev := res.Produced[0]
	result, err := sibling.ConsumeRouterEvents(ctx, now)
	must(t, err, "consume from sibling")
	waitRouterLaneIdle(t, sibling, ev.TaskID, false)
	if got := f.eventByID(t, ev.TaskID, ev.ID); result.Enqueued != 0 || got.Status != RouterEventPending || got.Attempt != 0 {
		t.Fatalf("sibling consumed owner event: %+v status=%s err=%s", result, got.Status, got.LastError)
	}
	// 即使旧队列仍握着同一事件，也不能跨根领取。
	if ok, err := sibling.store.ClaimEvent(ctx, ev.ID, sibling.claimerID); err != nil || ok {
		t.Fatalf("foreign CAS: %v %v", ok, err)
	}
	for range 2 {
		_, err = f.router.ConsumeRouterEvents(ctx, now)
		must(t, err, "owner consume")
		waitRouterLaneIdle(t, f.router, ev.TaskID, false)
	}
	done := f.eventByID(t, ev.TaskID, ev.ID)
	task := f.task(t, ev.TaskID)
	d, err := f.events.DecisionByTurn(ctx, ev.TaskID, ev.TurnID)
	must(t, err, "settlement decision")
	if done.Status != RouterEventDone || task.Status != StatusSuccess || d.Status != RouterDecisionApplied || len(f.decisions(t, ev.TaskID)) != 1 {
		t.Fatalf("event=%s task=%s decision=%s err=%s", done.Status, task.Status, d.Status, d.Error)
	}
}

func TestLCSharedRootRecovery(t *testing.T) {
	ctx := context.Background()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventRunSettled, TurnID: "in-flight"})
	ok, err := f.router.store.ClaimEvent(ctx, ev.ID, f.router.claimerID)
	if err != nil || !ok {
		t.Fatalf("owner claim=%v err=%v", ok, err)
	}
	d := &RouterDecision{ID: "own-dec", RootID: f.root.ID, TaskID: ev.TaskID, TurnID: "owner-turn", TriggerKind: RouterTriggerUserMessage, Status: RouterDecisionApplying}
	must(t, f.events.InsertDecision(ctx, d), "create owner decision")
	sibling := sharedCoordinateSibling(t, f)
	got := f.eventByID(t, ev.TaskID, ev.ID)
	live, err := f.events.DecisionByTurn(ctx, d.TaskID, d.TurnID)
	must(t, err, "owner decision")
	if got.Status != RouterEventClaimed || live.Status != RouterDecisionApplying {
		t.Fatalf("sibling startup changed event=%s decision=%s", got.Status, live.Status)
	}
	n, err := sibling.store.ReclaimStaleEvents(ctx, time.Now().Add(time.Hour), "foreign lease")
	if err != nil || n != 0 {
		t.Fatalf("foreign reclaim=%d err=%v", n, err)
	}
	n, err = f.router.store.RecoverClaimedEvents(ctx, "owner restart")
	if err != nil || n != 1 {
		t.Fatalf("owner recover=%d err=%v", n, err)
	}
}

// 外项目排在前面不能挤掉本项目的一批，补偿和定期清理也不能消费他人的额度。
func TestLCSharedRootMaintenance(t *testing.T) {
	ctx := context.Background()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	other := sharedCoordinateSibling(t, f)
	old := insertTerminalEvent(t, other.store, RouterEventRunSettled, "other-failed", RouterEventFailed, time.Hour, "other")
	own := insertTerminalEvent(t, f.router.store, RouterEventRunSettled, "owner-failed", RouterEventFailed, time.Minute, "owner")
	rows, err := f.router.store.ListFailedSettleEvents(ctx, time.Now().Add(-2*time.Hour), 1)
	if err != nil || len(rows) != 1 || rows[0].ID != own.ID {
		t.Fatalf("wrong compensation batch: %v %v", rows, err)
	}
	if ok, err := f.router.store.RequeueFailedEventForCompensation(ctx, old.ID, "different project"); err != nil || ok {
		t.Fatalf("foreign compensation=%v err=%v", ok, err)
	}
	n, err := f.router.store.PruneEvents(ctx, time.Now().Add(time.Hour), 10)
	if err != nil || n != 1 {
		t.Fatalf("owner cleanup=%d err=%v", n, err)
	}
	if status, err := f.events.eventStatus(ctx, old.ID); err != nil || status != RouterEventFailed {
		t.Fatalf("foreign event=%s err=%v", status, err)
	}
	foreign := f.addEvent(t, RouterEvent{RootID: other.rootID, TaskID: "task-2", Kind: RouterEventRunSettled, TurnID: "foreign-first"})
	backdatePendingEvent(t, f.events, foreign, time.Minute)
	first := f.addEvent(t, RouterEvent{Kind: RouterEventRunSettled, TurnID: "local-after"})
	rows, err = f.router.store.listPendingCoordinateEvents(ctx, 1)
	if err != nil || len(rows) != 1 || rows[0].ID != first.ID {
		t.Fatalf("wrong pending batch: %v %v", rows, err)
	}
}
