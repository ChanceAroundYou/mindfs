package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 进程重启时回收「永远等不到 replay」的 applying 决策。
//
// #158 现场：rdec_5e7b4279e477356d（startup_reconcile，actions_json=null，
// applied_seq=0，无会话）从 10:59:22Z 起一直停在 applying；它的 turn 没有对应
// 事件，replay 永远不会来。界面上永远显示「应用中断」。
//
// 安全边界：只删**确定没有副作用**的行（无动作、未推进、无会话）；有动作但
// 事件还 pending/claimed 的行必须留给 replay，不能在这里判死。

func ageDecision(t *testing.T, store *RouterStore, id string, age time.Duration) {
	t.Helper()
	when := time.Now().UTC().Add(-age).Format(routerTimeLayout)
	if _, err := store.db.Exec(`UPDATE router_decisions SET updated_at=? WHERE id=?`, when, id); err != nil {
		t.Fatalf("age decision %s: %v", id, err)
	}
}

func insertApplyingDecision(t *testing.T, store *RouterStore, id, taskID, turnID string, actions []RouterAction) {
	t.Helper()
	if err := store.InsertDecision(context.Background(), &RouterDecision{
		ID: id, TaskID: taskID, RootID: "root", TurnID: turnID,
		TriggerKind: RouterTriggerStartup, Status: RouterDecisionApplying, Actions: actions,
	}); err != nil {
		t.Fatalf("InsertDecision(%s): %v", id, err)
	}
}

func TestStartupSweepDeletesOrphanedEmptyApplyingDecision(t *testing.T) {
	ctx := context.Background()
	store := newRouterEventStore(t)
	insertApplyingDecision(t, store, "dec-empty", "task-1", "turn-empty", nil)
	ageDecision(t, store, "dec-empty", 10*time.Minute)

	// 一条指向该决策的活动：删除决策前必须清掉引用，不能留下悬空 id。
	activities := NewActivityStore(store.db)
	if err := activities.Insert(ctx, &TaskActivity{
		ID: "act-ref", TaskID: "task-1", RootID: "root", Type: "agent_reply",
		Status: ActivityStatusCompleted, RouterDecisionID: "dec-empty",
	}); err != nil {
		t.Fatalf("Insert activity: %v", err)
	}

	deleted, failed, err := store.SweepStaleInterruptedDecisions(ctx, 5*time.Minute, "sweep")
	if err != nil {
		t.Fatalf("SweepStaleInterruptedDecisions: %v", err)
	}
	if deleted != 1 || failed != 0 {
		t.Fatalf("deleted=%d failed=%d, want 1/0", deleted, failed)
	}
	if _, err := store.DecisionByTurn(ctx, "task-1", "turn-empty"); err == nil {
		t.Fatal("side-effect-free orphan decision must be deleted")
	}
	act, err := activities.Get(ctx, "act-ref")
	if err != nil {
		t.Fatalf("Get activity: %v", err)
	}
	if act.RouterDecisionID != "" {
		t.Fatalf("activity.router_decision_id = %q, want it cleared", act.RouterDecisionID)
	}
}

func TestStartupSweepMarksOrphanedActionDecisionFailed(t *testing.T) {
	ctx := context.Background()
	store := newRouterEventStore(t)
	insertApplyingDecision(t, store, "dec-actions", "task-1", "turn-actions", []RouterAction{{
		Kind: RouterActionSay, Body: "有动作", Seq: 0,
	}})
	ageDecision(t, store, "dec-actions", 10*time.Minute)

	deleted, failed, err := store.SweepStaleInterruptedDecisions(ctx, 5*time.Minute, "interrupted: no replayable event")
	if err != nil {
		t.Fatalf("SweepStaleInterruptedDecisions: %v", err)
	}
	if deleted != 0 || failed != 1 {
		t.Fatalf("deleted=%d failed=%d, want 0/1", deleted, failed)
	}
	decision, err := store.DecisionByTurn(ctx, "task-1", "turn-actions")
	if err != nil {
		t.Fatalf("DecisionByTurn: %v", err)
	}
	if decision.Status != RouterDecisionFailed || !strings.Contains(decision.Error, "no replayable event") {
		t.Fatalf("decision = %+v, want failed with the sweep reason", decision)
	}
}

func TestStartupSweepLeavesReplayableApplyingDecision(t *testing.T) {
	ctx := context.Background()
	store := newRouterEventStore(t)
	insertApplyingDecision(t, store, "dec-live", "task-1", "turn-live", []RouterAction{{
		Kind: RouterActionSay, Body: "还在跑", Seq: 0,
	}})
	ageDecision(t, store, "dec-live", 10*time.Minute)
	if _, _, err := store.InsertEvent(ctx, RouterEvent{
		ID: "revt-live", RootID: "root", TaskID: "task-1", RunID: "run-1",
		Kind: RouterEventStartupReconcile, InstanceKey: "run-1",
		UniqueKey: RouterEventUniqueKey("task-1", "run-1", RouterEventStartupReconcile, "run-1"),
		TurnID:    "turn-live", Status: RouterEventClaimed,
	}); err != nil {
		t.Fatalf("InsertEvent: %v", err)
	}

	deleted, failed, err := store.SweepStaleInterruptedDecisions(ctx, 5*time.Minute, "sweep")
	if err != nil {
		t.Fatalf("SweepStaleInterruptedDecisions: %v", err)
	}
	if deleted != 0 || failed != 0 {
		t.Fatalf("deleted=%d failed=%d, want 0/0 for a replayable decision", deleted, failed)
	}
	decision, err := store.DecisionByTurn(ctx, "task-1", "turn-live")
	if err != nil {
		t.Fatalf("DecisionByTurn: %v", err)
	}
	if decision.Status != RouterDecisionApplying {
		t.Fatalf("status = %q, want applying (replay owns it)", decision.Status)
	}
}

func TestStartupSweepIgnoresRecentApplyingDecision(t *testing.T) {
	ctx := context.Background()
	store := newRouterEventStore(t)
	insertApplyingDecision(t, store, "dec-fresh", "task-1", "turn-fresh", nil)

	deleted, failed, err := store.SweepStaleInterruptedDecisions(ctx, 5*time.Minute, "sweep")
	if err != nil {
		t.Fatalf("SweepStaleInterruptedDecisions: %v", err)
	}
	if deleted != 0 || failed != 0 {
		t.Fatalf("deleted=%d failed=%d, want 0/0 for a fresh decision", deleted, failed)
	}
}
