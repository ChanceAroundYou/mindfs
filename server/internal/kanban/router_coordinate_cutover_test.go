package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// coordinate 事件回合的单任务项目接管隔离回归（G-WTQ，第十三批）。
// 只验证旧 Router 事件入口按当前调度归属决定是否调用旧模型，不做真实切换。

type coordinateCutoverFixture struct {
	*coordinateFixture
	t       *testing.T
	env     *lcCutoverEnv
	binding ProjectContext
	main    ProjectContext
}

func newCoordinateCutoverFixture(t *testing.T, mode RouterMode) *coordinateCutoverFixture {
	t.Helper()
	f := newCoordinateFixture(t, mode)
	f.stopLoop(t)
	env := &lcCutoverEnv{
		t: t, ctx: context.Background(), dir: t.TempDir(),
		root: f.root, store: f.store,
		binding: lcCutoverDefaultBinding(f.root.ID, "task-1", 1),
	}
	main := lcCutoverBindingVariant(f.root.ID, "", ProjectMainContextKey,
		lcCutoverOwnerID, lcCutoverNodeID, lcCutoverInstanceID, 1)
	return &coordinateCutoverFixture{
		coordinateFixture: f, t: t, env: env, binding: env.binding, main: main,
	}
}

func (f *coordinateCutoverFixture) seedTaskBinding() {
	lcCutoverSeedBinding(f.t, f.store, f.binding)
}

func (f *coordinateCutoverFixture) seedMain() {
	lcCutoverSeedBinding(f.t, f.store, f.main)
}

func (f *coordinateCutoverFixture) cutoverReq(gen int64) ProjectCutoverRequest {
	return ProjectCutoverRequest{
		RootID: f.root.ID, TaskID: "task-1", Binding: f.binding, ExpectedGeneration: gen,
	}
}

func (f *coordinateCutoverFixture) freeze(gen int64) ProjectCutoverState {
	f.t.Helper()
	state, err := f.env.co().Freeze(f.env.ctx, f.cutoverReq(gen))
	must(f.t, err, "Freeze")
	return state
}

func (f *coordinateCutoverFixture) switchProject(gen int64) ProjectCutoverState {
	f.t.Helper()
	state, err := f.env.co().SwitchToProject(f.env.ctx, f.cutoverReq(gen))
	must(f.t, err, "SwitchToProject")
	return state
}

func (f *coordinateCutoverFixture) rollbackLegacy(gen int64) ProjectCutoverState {
	f.t.Helper()
	state, err := f.env.co().RollbackToLegacy(f.env.ctx, f.cutoverReq(gen))
	must(f.t, err, "RollbackToLegacy")
	return state
}

func (f *coordinateCutoverFixture) switchToProjectWithEvidence() ProjectCutoverState {
	f.t.Helper()
	f.seedTaskBinding()
	f.seedMain()
	state := f.freeze(0)
	state = f.switchProject(state.Generation)
	if state.Owner != ProjectCutoverSideProject || state.Phase != ProjectCutoverPhaseActive {
		f.t.Fatalf("switch state = %+v", state)
	}
	return state
}

func (f *coordinateCutoverFixture) modelCalls() int {
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	return len(f.agent.sessions)
}

func waitCutoverEvent(t *testing.T, f *coordinateCutoverFixture, eventID, status string) RouterEvent {
	t.Helper()
	var got RouterEvent
	waitForCondition(t, func() bool {
		got = f.eventByID(t, "task-1", eventID)
		return got.Status == status
	})
	return got
}

func consumeCutoverEvents(t *testing.T, router *RouterService) RouterCoordinateConsumeResult {
	t.Helper()
	res, err := router.ConsumeRouterEvents(context.Background(), time.Now().UTC())
	must(t, err, "ConsumeRouterEvents")
	return res
}

// 首个业务反例：任务已切到项目负责人且有同代主对话证据时，运行期心跳与
// Run 结算事件不应再启动旧 Router 模型。修复前这两类事件仍会各调一次旧模型。
func TestLCProjectCoordinateCutover(t *testing.T) {
	t.Run("project_owned_blocks_heartbeat_and_settled", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			kind RouterEventKind
			turn string
		}{
			{name: "turn_heartbeat", kind: RouterEventTurnHeartbeat, turn: "cut-heartbeat"},
			{name: "run_settled", kind: RouterEventRunSettled, turn: "cut-settled"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
				f.switchToProjectWithEvidence()
				event := RouterEvent{Kind: tc.kind, TurnID: tc.turn}
				if tc.kind == RouterEventRunSettled {
					lcCutoverAddRun(t, f.store, "task-1", "run-cut", RunflowNodeSuccess)
					event.RunID = "run-cut"
					event.UserActivityID = f.addUserActivity(t, "uact-cut-settled")
					f.recordSettlement(t, "run-cut")
				}
				ev := f.addEvent(t, event)
				consumeCutoverEvents(t, f.router)
				done := waitCutoverEvent(t, f, ev.ID, RouterEventSkipped)
				if calls := f.modelCalls(); calls != 0 {
					t.Fatalf("old model calls = %d, want 0 for project-owned %s", calls, tc.kind)
				}
				if !strings.Contains(done.LastError, "project") {
					t.Fatalf("skipped reason = %q, want project ownership reason", done.LastError)
				}
			})
		}
	})

	t.Run("unbound_legacy_keeps_old_model", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			kind RouterEventKind
			turn string
		}{
			{name: "turn_heartbeat", kind: RouterEventTurnHeartbeat, turn: "legacy-heartbeat"},
			{name: "run_settled", kind: RouterEventRunSettled, turn: "legacy-settled"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
				f.agent.calls = []scriptedRouterCall{{tool: "router_message_user", args: map[string]any{"body": "继续"}}}
				event := RouterEvent{Kind: tc.kind, TurnID: tc.turn}
				if tc.kind == RouterEventRunSettled {
					lcCutoverAddRun(t, f.store, "task-1", "run-legacy", RunflowNodeSuccess)
					event.RunID = "run-legacy"
					event.UserActivityID = f.addUserActivity(t, "uact-legacy-settled")
				}
				ev := f.addEvent(t, event)
				consumeCutoverEvents(t, f.router)
				waitCutoverEvent(t, f, ev.ID, RouterEventDone)
				if calls := f.modelCalls(); calls != 1 {
					t.Fatalf("old model calls = %d, want 1 on unbound legacy task", calls)
				}
			})
		}
	})

	t.Run("project_owner_without_evidence_holds", func(t *testing.T) {
		f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
		f.seedTaskBinding()
		state := f.freeze(0)
		f.switchProject(state.Generation) // 没有同代主对话证据
		ev := f.addEvent(t, RouterEvent{Kind: RouterEventTurnHeartbeat, TurnID: "no-evidence"})
		consumeCutoverEvents(t, f.router)
		waitRouterLaneIdle(t, f.router, "task-1", true)
		got := f.eventByID(t, "task-1", ev.ID)
		if got.Status != RouterEventPending || got.Attempt != 0 {
			t.Fatalf("event = %+v, want pending without attempt increment", got)
		}
		if !strings.Contains(got.LastError, routerCutoverHoldPrefix) ||
			!strings.Contains(got.LastError, "resolve project main") {
			t.Fatalf("hold reason = %q", got.LastError)
		}
		if got.ClaimedBy != "" || !got.CompletedAt.IsZero() {
			t.Fatalf("held event still claimed/completed: %+v", got)
		}
		if calls := f.modelCalls(); calls != 0 {
			t.Fatalf("old model calls = %d, want 0 without takeover evidence", calls)
		}
	})

	t.Run("frozen_and_unknown_binding_hold", func(t *testing.T) {
		t.Run("frozen_legacy", func(t *testing.T) {
			f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
			f.seedTaskBinding()
			f.freeze(0)
			ev := f.addEvent(t, RouterEvent{Kind: RouterEventTurnHeartbeat, TurnID: "frozen-heartbeat"})
			consumeCutoverEvents(t, f.router)
			waitRouterLaneIdle(t, f.router, "task-1", true)
			got := f.eventByID(t, "task-1", ev.ID)
			if got.Status != RouterEventPending || got.Attempt != 0 || got.ClaimedBy != "" {
				t.Fatalf("frozen event = %+v, want pending with no attempt/claim", got)
			}
			if !strings.Contains(got.LastError, "phase frozen") {
				t.Fatalf("hold reason = %q", got.LastError)
			}
			if calls := f.modelCalls(); calls != 0 {
				t.Fatalf("old model calls = %d, want 0 while frozen", calls)
			}
			// 退避窗口内不再重复入队。
			if res := consumeCutoverEvents(t, f.router); res.Enqueued != 0 {
				t.Fatalf("backoff re-enqueued held event: %+v", res)
			}
		})
		t.Run("unknown_binding", func(t *testing.T) {
			f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
			f.switchToProjectWithEvidence()
			if _, err := f.store.db.ExecContext(context.Background(),
				`DELETE FROM project_contexts WHERE root_id = ? AND task_id = ?`,
				f.root.ID, "task-1"); err != nil {
				t.Fatalf("delete task binding: %v", err)
			}
			ev := f.addEvent(t, RouterEvent{Kind: RouterEventTurnHeartbeat, TurnID: "lost-binding"})
			consumeCutoverEvents(t, f.router)
			waitRouterLaneIdle(t, f.router, "task-1", true)
			got := f.eventByID(t, "task-1", ev.ID)
			if got.Status != RouterEventPending || got.Attempt != 0 {
				t.Fatalf("unknown binding event = %+v, want pending", got)
			}
			if !strings.Contains(got.LastError, "resolve task") {
				t.Fatalf("hold reason = %q", got.LastError)
			}
			if calls := f.modelCalls(); calls != 0 {
				t.Fatalf("old model calls = %d, want 0 on unknown binding", calls)
			}
		})
	})

	t.Run("enqueue_then_freeze_holds_before_model", func(t *testing.T) {
		f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
		f.seedTaskBinding() // 旧方活跃，尚未冻结
		ev := f.addEvent(t, RouterEvent{Kind: RouterEventTurnHeartbeat, TurnID: "enqueued-then-frozen"})
		trigger, kind := routerTriggerForEvent(ev)
		if kind == "" {
			t.Fatal("event did not map to a trigger")
		}
		gate := f.router.turnGate("task-1")
		gate.Lock()
		f.router.Enqueue(trigger)
		f.freeze(0)
		gate.Unlock()
		waitRouterLaneIdle(t, f.router, "task-1", true)
		got := f.eventByID(t, "task-1", ev.ID)
		if got.Status != RouterEventPending || !strings.Contains(got.LastError, "phase frozen") {
			t.Fatalf("enqueued-then-frozen event = %+v", got)
		}
		if calls := f.modelCalls(); calls != 0 {
			t.Fatalf("old model calls = %d, want 0 after freeze-before-turn", calls)
		}
	})

	t.Run("preserved_user_worker_stop_and_rollback", func(t *testing.T) {
		f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
		f.agent.calls = []scriptedRouterCall{{tool: "router_message_user", args: map[string]any{"body": "收到"}}}
		state := f.switchToProjectWithEvidence()

		worker := f.addEvent(t, RouterEvent{Kind: RouterEventWorkerRequest, TurnID: "cut-worker"})
		consumeCutoverEvents(t, f.router)
		waitCutoverEvent(t, f, worker.ID, RouterEventDone)
		if calls := f.modelCalls(); calls != 1 {
			t.Fatalf("worker_request old model calls = %d, want 1", calls)
		}

		user := f.addUserActivity(t, "uact-turn-settled")
		turnSettled := f.addEvent(t, RouterEvent{Kind: RouterEventTurnSettled, TurnID: "cut-turn-settled", UserActivityID: user})
		consumeCutoverEvents(t, f.router)
		waitCutoverEvent(t, f, turnSettled.ID, RouterEventDone)
		if calls := f.modelCalls(); calls != 2 {
			t.Fatalf("turn_settled old model calls = %d, want 2", calls)
		}

		interrupted := f.addEvent(t, RouterEvent{Kind: RouterEventTurnInterrupted, TurnID: "cut-interrupted"})
		consumeCutoverEvents(t, f.router)
		waitCutoverEvent(t, f, interrupted.ID, RouterEventDone)
		if calls := f.modelCalls(); calls != 3 {
			t.Fatalf("turn_interrupted old model calls = %d, want 3", calls)
		}

		if _, _, err := f.activity.PostTaskMessage(context.Background(), TaskMessageInput{
			RootID: f.root.ID, TaskID: "task-1", Body: "停止当前执行",
		}); err != nil {
			t.Fatalf("PostTaskMessage: %v", err)
		}
		waitForCondition(t, func() bool {
			for _, d := range f.decisions(t, "task-1") {
				if d.TriggerKind == RouterTriggerUserMessage && d.Status == RouterDecisionApplied {
					return true
				}
			}
			return false
		})
		if calls := f.modelCalls(); calls != 4 {
			t.Fatalf("user stop instruction old model calls = %d, want 4", calls)
		}

		frozen := f.freeze(state.Generation)
		rolled := f.rollbackLegacy(frozen.Generation)
		if rolled.Owner != ProjectCutoverSideLegacy || rolled.Phase != ProjectCutoverPhaseActive {
			t.Fatalf("rollback state = %+v", rolled)
		}
		lcCutoverAddRun(t, f.store, "task-1", "run-rollback", RunflowNodeSuccess)
		heartbeat := f.addEvent(t, RouterEvent{Kind: RouterEventTurnHeartbeat, TurnID: "rollback-heartbeat"})
		settled := f.addEvent(t, RouterEvent{Kind: RouterEventRunSettled, TurnID: "rollback-settled",
			RunID: "run-rollback", UserActivityID: f.addUserActivity(t, "uact-rollback")})
		consumeCutoverEvents(t, f.router)
		waitCutoverEvent(t, f, heartbeat.ID, RouterEventDone)
		waitCutoverEvent(t, f, settled.ID, RouterEventDone)
		if calls := f.modelCalls(); calls != 6 {
			t.Fatalf("rollback old model calls = %d, want 6", calls)
		}
	})
}

func (f *coordinateCutoverFixture) recordSettlement(t *testing.T, run string) {
	t.Helper()
	request := "wake-" + run
	_, err := f.store.ProjectCutover().ClaimExecution(t.Context(), ProjectCutoverClaimRequest{
		RootID: f.root.ID, TaskID: "task-1", Binding: f.binding, Side: ProjectCutoverSideProject, EffectID: request, ExpectedGeneration: 2,
	})
	must(t, err, "claim wake")
	_, _, err = f.svc.PostProjectTaskEvent(t.Context(), f.main, TaskWakeBatch{RootID: f.root.ID, RequestID: request,
		TaskWakeTarget: TaskWakeTarget{SessionKey: "sender", UserID: "account"},
		Events:         []TaskWakeEvent{{TaskID: "task-1", RunID: run, Reason: "review"}}})
	must(t, err, "record run settlement")
}

func TestLCProjectCoordinateCutoverMissingReceipt(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	lcCutoverAddRun(t, f.store, "task-1", "run-current", RunflowNodeSuccess)
	f.recordSettlement(t, "run-older")
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventRunSettled, TurnID: "current", RunID: "run-current", UserActivityID: f.addUserActivity(t, "settle-current")})
	consumeCutoverEvents(t, f.router)
	waitRouterLaneIdle(t, f.router, "task-1", true)
	got := f.eventByID(t, "task-1", ev.ID)
	if got.Status != RouterEventPending || f.modelCalls() != 0 || got.Attempt != 0 {
		t.Fatalf("without matching receipt: status=%s calls=%d attempts=%d", got.Status, f.modelCalls(), got.Attempt)
	}
	f.recordSettlement(t, "run-current")
	_, err := f.store.db.ExecContext(t.Context(), "UPDATE router_events SET updated_at=? WHERE id=?", time.Now().UTC().Add(-time.Minute).Format(routerTimeLayout), ev.ID)
	must(t, err, "expire backoff")
	consumeCutoverEvents(t, f.router)
	waitCutoverEvent(t, f, ev.ID, RouterEventSkipped)
	if f.modelCalls() != 0 {
		t.Fatal("old model called after project handoff")
	}
}

func TestCoordinateCutoverPrecedesLegacyOriginGate(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventRunSettled, RunID: "no-receipt", TurnID: "no-origin"})
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	got := f.eventByID(t, "task-1", ev.ID)
	if got.Status != RouterEventPending || !strings.HasPrefix(got.LastError, routerCutoverHoldPrefix) {
		t.Fatalf("event must wait for project receipt, got %+v", got)
	}
}
