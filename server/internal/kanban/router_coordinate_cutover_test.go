package kanban

import (
	"context"
	"errors"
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
	f.router.legacyModelForTest = false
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
	if _, err := f.svc.ProjectPilotRegister(f.env.ctx, f.root.ID, "task-1", state.Generation, "test", time.Hour); err != nil {
		f.t.Fatalf("register pilot: %v", err)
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

	t.Run("unbound_task_holds_event", func(t *testing.T) {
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
				f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
				got := f.eventByID(t, "task-1", ev.ID)
				if got.Status != RouterEventPending || !strings.HasPrefix(got.LastError, routerCutoverHoldPrefix) || f.modelCalls() != 0 {
					t.Fatalf("unbound event: %+v calls=%d", got, f.modelCalls())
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

func TestCoordinateProjectTurnSettledForward(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventTurnSettled, RunID: "run-1", TurnID: "turn-1", Summary: "worker finished", PayloadJSON: `{"node_run_id":"node-run-1"}`})
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	got := f.eventByID(t, "task-1", ev.ID)
	if got.Status != RouterEventPending {
		t.Fatalf("event before receipt: %+v", got)
	}
	receipt, err := f.store.ProjectInbox().GetReceipt(context.Background(), "router-event:"+ev.ID)
	if err != nil || receipt.State != ProjectInboxReceived {
		t.Fatalf("receipt: %+v, %v; event: %+v", receipt, err, got)
	}
	var body string
	if err := f.store.db.QueryRowContext(context.Background(), `SELECT body FROM project_inbox_messages WHERE request_id=?`, receipt.RequestID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{ev.ID, "node-run-1", "worker finished"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body %q missing %q", body, want)
		}
	}
	if f.modelCalls() != 0 {
		t.Fatalf("legacy model called")
	}
	// Replaying before processing reuses the durable inbox entry.
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	var count int
	if err := f.store.db.QueryRowContext(context.Background(), `SELECT count(*) FROM project_inbox_messages WHERE request_id=?`, receipt.RequestID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("replayed inbox count=%d err=%v", count, err)
	}
	frozen := f.freeze(2)
	if frozen.UnresolvedClaims != 1 {
		t.Fatalf("frozen claims: %+v", frozen)
	}
	target := ProjectInboxTarget{RootID: receipt.RootID, ProjectID: receipt.ProjectID, SessionKey: receipt.SessionKey, TaskID: receipt.TaskID, BindingVersion: receipt.BindingVersion}
	if _, _, err := f.store.ProjectInbox().Consume(context.Background(), ProjectInboxConsume{RequestID: receipt.RequestID, TurnID: "project-turn", Target: target}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.ProjectInbox().ConfirmProcessed(context.Background(), ProjectInboxProcessRequest{RequestID: receipt.RequestID, Evidence: "handled"}); err != nil {
		t.Fatal(err)
	}
	decision := f.router.coordinateEventCutoverGate(context.Background(), f.root.ID, ev)
	if decision.action != coordinateCutoverOwnedByProject {
		t.Fatalf("frozen recovery: %+v", decision)
	}
	decision = f.router.coordinateEventCutoverGate(context.Background(), f.root.ID, ev)
	if decision.action != coordinateCutoverOwnedByProject {
		t.Fatalf("replay: %+v", decision)
	}
}

func TestCoordinateLegacyEventRemainsRecoverable(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	user := f.addUserActivity(t, "uact-legacy-hold")
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventTurnSettled, TurnID: "legacy-hold", UserActivityID: user})
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	got := f.eventByID(t, "task-1", ev.ID)
	if got.Status != RouterEventPending || !strings.HasPrefix(got.LastError, routerCutoverHoldPrefix) || f.modelCalls() != 0 {
		t.Fatalf("legacy event must remain recoverable: %+v calls=%d", got, f.modelCalls())
	}
}

func TestProjectInstructionForwardRetainsUserOriginAndQueue(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ctx := context.Background()
	msg, _, err := f.store.MessageQueue().Enqueue(ctx, QueuedMessage{ID: "user-msg-1", RootID: f.root.ID, TaskID: "task-1", TargetKind: MessageTargetRouter, State: MessageStateQueued, Body: "please investigate", PayloadJSON: `{}`, IdempotencyKey: "task-message:test"})
	if err != nil {
		t.Fatal(err)
	}
	trigger := RouterTrigger{RootID: f.root.ID, UserMessage: &RouterUserMessage{ID: msg.ID, Body: msg.Body}}
	f.router.runRouterTurn("task-1", trigger)
	var id, origin, body, source string
	if err := f.store.db.QueryRowContext(ctx, `SELECT id,origin,body,source FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+msg.ID).Scan(&id, &origin, &body, &source); err != nil {
		t.Fatal(err)
	}
	if origin != ProjectDialogOriginUser || body != msg.Body || source != "task:task-1" {
		t.Fatalf("wrong user message: %s %q %s", origin, body, source)
	}
	if _, err := f.store.MessageQueue().GetMessage(ctx, msg.ID); err != nil {
		t.Fatal(err)
	}
	receipt, err := f.store.ProjectInbox().GetReceipt(ctx, projectDialogInboxRequestID(id))
	if err != nil {
		t.Fatal(err)
	}
	frozen := f.freeze(2)
	if frozen.UnresolvedClaims != 1 {
		t.Fatalf("frozen instruction claims: %+v", frozen)
	}
	target := ProjectInboxTarget{RootID: receipt.RootID, ProjectID: receipt.ProjectID, SessionKey: receipt.SessionKey, TaskID: receipt.TaskID, BindingVersion: receipt.BindingVersion}
	if _, _, err := f.store.ProjectInbox().Consume(ctx, ProjectInboxConsume{RequestID: receipt.RequestID, TurnID: "project-turn", Target: target}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.ProjectInbox().ConfirmProcessed(ctx, ProjectInboxProcessRequest{RequestID: receipt.RequestID, Evidence: "handled"}); err != nil {
		t.Fatal(err)
	}
	f.router.runRouterTurn("task-1", trigger)
	if _, err := f.store.MessageQueue().GetMessage(ctx, msg.ID); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("message still pending: %v", err)
	}
}

func TestProjectInstructionWaitsForAssignment(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	ctx := context.Background()
	msg, _, err := f.store.MessageQueue().Enqueue(ctx, QueuedMessage{ID: "wait-message", RootID: f.root.ID, TaskID: "task-1", TargetKind: MessageTargetRouter, State: MessageStateQueued, Body: "continue", PayloadJSON: `{}`, IdempotencyKey: "task-message:wait"})
	if err != nil {
		t.Fatal(err)
	}
	trigger := RouterTrigger{RootID: f.root.ID, UserMessage: &RouterUserMessage{ID: msg.ID, Body: msg.Body}}
	f.router.runRouterTurn("task-1", trigger)
	if _, err := f.store.MessageQueue().GetMessage(ctx, msg.ID); err != nil {
		t.Fatal(err)
	}
	if f.modelCalls() != 0 {
		t.Fatal("legacy model called")
	}
	f.switchToProjectWithEvidence()
	f.router.runRouterTurn("task-1", trigger)
	var origin string
	if err := f.store.db.QueryRowContext(ctx, `SELECT origin FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+msg.ID).Scan(&origin); err != nil || origin != ProjectDialogOriginUser {
		t.Fatalf("recovered origin=%q err=%v", origin, err)
	}
}

func TestProjectInstructionDoesNotPromoteWorkerToUser(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ctx := context.Background()
	msg, _, err := f.store.MessageQueue().Enqueue(ctx, QueuedMessage{ID: "worker-msg", RootID: f.root.ID, TaskID: "task-1", TargetKind: MessageTargetRouter, State: MessageStateQueued, Body: "worker observation", PayloadJSON: `{"origin":"worker"}`, IdempotencyKey: "task-message:worker"})
	if err != nil {
		t.Fatal(err)
	}
	f.router.runRouterTurn("task-1", RouterTrigger{RootID: f.root.ID, UserMessage: &RouterUserMessage{ID: msg.ID}})
	var n int
	if err := f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_dialog_messages WHERE client_message_id=? AND origin=?`, "task-instruction:"+msg.ID, ProjectDialogOriginUser).Scan(&n); err != nil || n != 0 {
		t.Fatalf("worker promoted to user: count=%d err=%v", n, err)
	}
	if _, err := f.store.MessageQueue().GetMessage(ctx, msg.ID); err != nil {
		t.Fatal(err)
	}
	receipt, err := f.store.ProjectInbox().GetReceipt(ctx, "task-instruction:"+msg.ID)
	if err != nil || receipt.State != ProjectInboxReceived {
		t.Fatalf("worker event receipt: %+v err=%v", receipt, err)
	}
}

func TestCoordinateEventWaitsForRegistrationRenewal(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	state := f.switchToProjectWithEvidence()
	ctx := context.Background()
	if _, err := f.svc.ProjectPilotRevoke(ctx, f.root.ID, "task-1", state.Generation); err != nil {
		t.Fatal(err)
	}
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventWorkerRequest, RunID: "run-1", TurnID: "request-1", InstanceKey: "req-1"})
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	got := f.eventByID(t, "task-1", ev.ID)
	if got.Status != RouterEventPending || !strings.HasPrefix(got.LastError, routerCutoverHoldPrefix) {
		t.Fatalf("unregistered event: %+v", got)
	}
	if _, err := f.store.ProjectInbox().GetReceipt(ctx, "router-event:"+ev.ID); !errors.Is(err, ErrProjectInboxNotFound) {
		t.Fatalf("unregistered receipt: %v", err)
	}
	if _, err := f.svc.ProjectPilotRegister(ctx, f.root.ID, "task-1", state.Generation, "test", time.Hour); err != nil {
		t.Fatal(err)
	}
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	if _, err := f.store.ProjectInbox().GetReceipt(ctx, "router-event:"+ev.ID); err != nil {
		t.Fatal(err)
	}
}

func TestCoordinateStaleScheduledCheckDoesNotForward(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventScheduledCheck, TurnID: "old-check", PayloadJSON: `{"cutover_generation":1,"due":1}`})
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	got := f.eventByID(t, "task-1", ev.ID)
	if got.Status != RouterEventPending || !strings.HasPrefix(got.LastError, routerCutoverHoldPrefix) || f.modelCalls() != 0 {
		t.Fatalf("stale scheduled check: %+v", got)
	}
	if _, err := f.store.ProjectInbox().GetReceipt(context.Background(), "router-event:"+ev.ID); !errors.Is(err, ErrProjectInboxNotFound) {
		t.Fatalf("stale check receipt: %v", err)
	}
}

func TestProjectInstructionConcurrentForwardIsIdempotent(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ctx := context.Background()
	msg, _, err := f.store.MessageQueue().Enqueue(ctx, QueuedMessage{ID: "race-message", RootID: f.root.ID, TaskID: "task-1", TargetKind: MessageTargetRouter, State: MessageStateQueued, Body: "race", PayloadJSON: `{}`, IdempotencyKey: "task-message:race"})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { done <- f.router.forwardOneProjectInstruction(ctx, f.store, msg) }()
	}
	<-done
	<-done
	// A replay also recovers a contender that observed a transient SQLite lock.
	_ = f.router.forwardOneProjectInstruction(ctx, f.store, msg)
	var count int
	if err := f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+msg.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("messages=%d err=%v", count, err)
	}
	if _, err := f.store.MessageQueue().GetMessage(ctx, msg.ID); err != nil {
		t.Fatal(err)
	}
}

func TestCoordinateScheduledClaimSettlesAfterTaskEnds(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ctx := context.Background()
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventScheduledCheck, TurnID: "scheduled-live", PayloadJSON: `{"cutover_generation":2,"due":1}`})
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	receipt, err := f.store.ProjectInbox().GetReceipt(ctx, "router-event:"+ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.setTaskStatus(t, "task-1", StatusSuccess)
	target := ProjectInboxTarget{RootID: receipt.RootID, ProjectID: receipt.ProjectID, SessionKey: receipt.SessionKey, TaskID: receipt.TaskID, BindingVersion: receipt.BindingVersion}
	if _, _, err := f.store.ProjectInbox().Consume(ctx, ProjectInboxConsume{RequestID: receipt.RequestID, TurnID: "project-turn", Target: target}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.ProjectInbox().ConfirmProcessed(ctx, ProjectInboxProcessRequest{RequestID: receipt.RequestID, Evidence: "handled"}); err != nil {
		t.Fatal(err)
	}
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	got := f.eventByID(t, "task-1", ev.ID)
	if got.Status != RouterEventSkipped || f.modelCalls() != 0 {
		t.Fatalf("settled schedule: %+v", got)
	}
	state, err := f.store.ProjectCutover().ResolveTask(ctx, f.root.ID, "task-1")
	if err != nil || state.UnresolvedClaims != 0 {
		t.Fatalf("claims %+v err=%v", state, err)
	}
}
