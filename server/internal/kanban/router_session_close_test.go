package kanban

import (
	"context"
	"testing"
	"time"
)

// 空闲关闭是**正常生命周期**，不是错误：它过去把 "idle timeout" 写进
// router_sessions.last_error，排查线上问题时每一行已关闭的会话都像出过错。
func TestIdleSweepClosesSessionWithoutRecordingError(t *testing.T) {
	ctx := context.Background()
	store, _, _ := newDirectReplyRecoveryFixture(t, "task-idle", "sess-idle", StatusWaitingUser)
	routerStore := NewRouterStore(store.db)
	if err := routerStore.UpsertSession(ctx, &RouterSessionRecord{
		Scope: RouterScopeTask, OwnerID: "task-idle", RootID: "root", SessionKey: "router-task-idle",
		Status: RouterSessionActive, LastTurnAt: time.Now().Add(-2 * time.Hour),
	}); err != nil {
		t.Fatalf("UpsertSession: %v", err)
	}
	rs := &RouterService{rootID: "root", store: routerStore, closed: make(chan struct{}), lanes: map[string]*routerLane{}}

	rs.sweepIdleOnce(time.Hour)

	record, err := routerStore.Session(ctx, RouterScopeTask, "task-idle")
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if record.Status != RouterSessionClosed {
		t.Fatalf("status = %q, want closed", record.Status)
	}
	if record.LastError != "" {
		t.Fatalf("正常空闲关闭写了 last_error = %q，排查时会被当成故障", record.LastError)
	}
}

// #152（2026-12-06 19:18:45）：任务空闲数小时后第一轮开始，OpenSession 还没
// 返回，sweeper 就按回合结束时间判空闲关了会话。关闭必须与回合互斥：回合
// 在跑（或正要跑）时跳过，回合结束后 LastTurnAt 会刷新。
func TestIdleSweepSkipsRunningTurn(t *testing.T) {
	ctx := context.Background()
	store, _, _ := newDirectReplyRecoveryFixture(t, "task-busy", "sess-busy", StatusWaitingUser)
	routerStore := NewRouterStore(store.db)
	if err := routerStore.UpsertSession(ctx, &RouterSessionRecord{
		Scope: RouterScopeTask, OwnerID: "task-busy", RootID: "root", SessionKey: "router-task-busy",
		Status: RouterSessionActive, LastTurnAt: time.Now().Add(-2 * time.Hour),
	}); err != nil {
		t.Fatalf("UpsertSession: %v", err)
	}
	rs := &RouterService{rootID: "root", store: routerStore, closed: make(chan struct{}), lanes: map[string]*routerLane{}}

	gate := rs.turnGate("task-busy")
	gate.Lock()
	rs.sweepIdleOnce(time.Hour)
	record, err := routerStore.Session(ctx, RouterScopeTask, "task-busy")
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if record.Status != RouterSessionActive {
		t.Fatalf("swept a session while its turn was running: status = %q", record.Status)
	}
	gate.Unlock()

	rs.sweepIdleOnce(time.Hour)
	record, err = routerStore.Session(ctx, RouterScopeTask, "task-busy")
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if record.Status != RouterSessionClosed {
		t.Fatalf("after the turn ended status = %q, want closed", record.Status)
	}
}
