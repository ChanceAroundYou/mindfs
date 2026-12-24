package kanban

// Project Router 3b 指令顺序与打断（G-WTQ）。
//
// TDD 目标测试：覆盖自然结束、换绑、旧指令/动作重放、强制排队、Worker 反向打断、
// 普通会话推进版本、项目决定版本冲突、新要求未解释冲突，以及限时打断效果不明。

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
)

type lcRaceCanceller struct {
	mu       sync.Mutex
	calls    []string
	onCancel func(ctx context.Context, nr RunflowNode) error
}

func (c *lcRaceCanceller) CancelWorkflowNode(ctx context.Context, nr RunflowNode) error {
	c.mu.Lock()
	c.calls = append(c.calls, nr.ID+"@"+nr.SessionKey)
	fn := c.onCancel
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, nr)
	}
	return nil
}

func (c *lcRaceCanceller) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

func lcRaceSetup(t *testing.T, name string, canceller *lcRaceCanceller) (*Service, *TaskStore, *ActivityService, Task, string) {
	t.Helper()
	svc, store, act, task, nrID := lcSettleHarness(t, "task-race-"+name, "run-race-"+name)
	svc.WorkflowNodeCancellerPort = canceller
	act, err := svc.ActivityServiceForRoot(task.RootID)
	must(t, err, "ActivityServiceForRoot")
	return svc, store, act, task, nrID
}

func lcRaceDecision(task Task, id string, action RouterAction) *RouterDecision {
	return &RouterDecision{
		ID: id, RootID: task.RootID, TaskID: task.ID,
		TriggerKind: RouterTriggerTurnSettled, Actions: []RouterAction{action},
	}
}

func lcRaceSend(nrID, body, mode string) RouterAction {
	return RouterAction{Seq: 1, Kind: RouterActionSendToNode, NodeID: "node-1", RunflowNodeID: nrID, Body: body, Mode: mode}
}

func lcRacePending(t *testing.T, store *TaskStore, taskID string) int {
	t.Helper()
	pending, err := store.MessageQueue().ListPending(context.Background(), taskID)
	must(t, err, "ListPending")
	return len(pending)
}

// lcBlockingRouterAgent 在第一轮卡住，用于验证 Worker 反向请求不能抢占
// Router 当前回合，只能在 lane 里等当前回合成败落定后顺序执行。
type lcBlockingRouterAgent struct {
	mu      sync.Mutex
	prompts []string
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (a *lcBlockingRouterAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.mu.Lock()
	idx := len(a.prompts)
	a.prompts = append(a.prompts, req.Prompt)
	a.mu.Unlock()
	if idx == 0 {
		a.once.Do(func() { close(a.entered) })
		select {
		case <-a.release:
		case <-ctx.Done():
			return RouterAgentResult{}, ctx.Err()
		}
	}
	return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "noted"}, nil
}

func (a *lcBlockingRouterAgent) CloseRouterSession(context.Context, string, string) error { return nil }

func (a *lcBlockingRouterAgent) promptCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.prompts)
}

func lcWaitCondition(t *testing.T, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestLCInterruptRace(t *testing.T) {
	ctx := context.Background()

	t.Run("natural_end", func(t *testing.T) {
		canceller := &lcRaceCanceller{}
		svc, store, act, task, nrID := lcRaceSetup(t, "natural", canceller)
		lcSettleTurn(t, svc, store, task, nrID, "turn-natural-1")
		for _, tc := range []struct {
			name   string
			action RouterAction
			decID  string
		}{
			{"send", lcRaceSend(nrID, "方向不对，先停手", "interrupt"), "dec-natural-send"},
			{"interrupt", RouterAction{Seq: 1, Kind: RouterActionInterruptNode, RunflowNodeID: nrID, Reason: "停下"}, "dec-natural-int"},
		} {
			dec := lcRaceDecision(task, tc.decID, tc.action)
			must(t, act.ApplyRouteActions(ctx, dec), "first %s", tc.name)
			must(t, act.ApplyRouteActions(ctx, dec), "replay %s", tc.name)
		}
		if got := canceller.count(); got != 0 {
			t.Fatalf("interrupts after settled natural end = %d, want 0", got)
		}
		if got := lcRacePending(t, store, task.ID); got != 0 {
			t.Fatalf("stale instruction delivered after natural end: pending=%d, want 0", got)
		}
	})

	t.Run("rebind_during_interrupt", func(t *testing.T) {
		canceller := &lcRaceCanceller{}
		_, store, act, task, nrID := lcRaceSetup(t, "rebind", canceller)
		canceller.onCancel = func(ctx context.Context, _ RunflowNode) error {
			lcExec(t, ctx, store, `UPDATE runflow_nodes
				SET session_key = ?, binding_version = binding_version + 1, execution_gen = execution_gen + 1
				WHERE id = ?`, "sess-rebound", nrID)
			return nil
		}
		dec := lcRaceDecision(task, "dec-rebind", lcRaceSend(nrID, "旧会话的指令", "interrupt"))
		err := act.ApplyRouteActions(ctx, dec)
		if !errors.Is(err, ErrProjectInterruptBindingChanged) {
			t.Fatalf("first err = %v, want ErrProjectInterruptBindingChanged", err)
		}
		if got := canceller.count(); got != 1 {
			t.Fatalf("interrupts = %d, want 1", got)
		}
		if got := lcRacePending(t, store, task.ID); got != 0 {
			t.Fatalf("message delivered to rebound target: pending=%d, want 0", got)
		}
		err = act.ApplyRouteActions(ctx, dec)
		if !errors.Is(err, ErrProjectInterruptBindingChanged) {
			t.Fatalf("replay err = %v, want ErrProjectInterruptBindingChanged", err)
		}
		if got := canceller.count(); got != 1 {
			t.Fatalf("interrupts after replay = %d, want 1", got)
		}
	})

	t.Run("old_instruction_replay", func(t *testing.T) {
		canceller := &lcRaceCanceller{}
		svc, store, act, task, nrID := lcRaceSetup(t, "replay", canceller)
		canceller.onCancel = func(context.Context, RunflowNode) error {
			lcSettleTurn(t, svc, store, task, nrID, "turn-replay-1")
			return nil
		}
		dec := lcRaceDecision(task, "dec-replay", lcRaceSend(nrID, "先暂停重算", "interrupt"))
		must(t, act.ApplyRouteActions(ctx, dec), "first apply")
		fresh, err := svc.ActivityServiceForRoot(task.RootID)
		must(t, err, "fresh ActivityService")
		must(t, fresh.ApplyRouteActions(ctx, dec), "replay via fresh service")
		if got := canceller.count(); got != 1 {
			t.Fatalf("interrupts after replay = %d, want 1", got)
		}
		if got := lcRacePending(t, store, task.ID); got != 1 {
			t.Fatalf("pending messages after replay = %d, want 1", got)
		}
	})

	t.Run("forced_queue", func(t *testing.T) {
		canceller := &lcRaceCanceller{}
		_, store, act, task, nrID := lcRaceSetup(t, "queue", canceller)
		dec := lcRaceDecision(task, "dec-queue", lcRaceSend(nrID, "排队先做这一步", "queue"))
		must(t, act.ApplyRouteActions(ctx, dec), "first queue apply")
		must(t, act.ApplyRouteActions(ctx, dec), "queue replay")
		if got := canceller.count(); got != 0 {
			t.Fatalf("queue mode interrupts = %d, want 0", got)
		}
		if got := lcRacePending(t, store, task.ID); got != 1 {
			t.Fatalf("queued messages = %d, want 1", got)
		}
	})

	t.Run("session_operation_advances_version", func(t *testing.T) {
		canceller := &lcRaceCanceller{}
		_, store, act, task, nrID := lcRaceSetup(t, "opversion", canceller)
		row, err := store.RunflowNodeByID(ctx, nrID)
		must(t, err, "RunflowNodeByID")
		body := "版本过期后不得执行"
		now := time.Now().UTC()
		must(t, store.ProjectInterrupts().RecordPrepared(ctx, ProjectInterruptAction{
			RootID: task.RootID, TaskID: task.ID, DecisionID: "dec-opversion", ActionSeq: 1,
			ActionKind: string(RouterActionSendToNode), BodyHash: projectInterruptBodyHash(body),
			NodeID: "node-1", RunflowNodeID: nrID, SessionKey: row.SessionKey,
			BindingVersion: row.BindingVersion, ExecutionGen: row.ExecutionGen,
			TaskVersion: 0, ProjectDecisionVersion: 0, State: ProjectInterruptStatePrepared,
			CreatedAt: now, UpdatedAt: now,
		}), "RecordPrepared")
		change, err := store.ProjectInstructions().RecordSessionOperation(ctx, task.RootID, task.ID, "op-1", "普通会话推进")
		must(t, err, "RecordSessionOperation")
		if change.Seq != 1 {
			t.Fatalf("session operation seq = %d, want 1", change.Seq)
		}
		dec := lcRaceDecision(task, "dec-opversion", lcRaceSend(nrID, body, "interrupt"))
		err = act.ApplyRouteActions(ctx, dec)
		if !errors.Is(err, ErrProjectInterruptStale) {
			t.Fatalf("apply err = %v, want ErrProjectInterruptStale", err)
		}
		if canceller.count() != 0 || lcRacePending(t, store, task.ID) != 0 {
			t.Fatalf("stale action executed: interrupts=%d pending=%d", canceller.count(), lcRacePending(t, store, task.ID))
		}
	})

	t.Run("project_decision_version_advances", func(t *testing.T) {
		canceller := &lcRaceCanceller{}
		svc, store, act, task, nrID := lcRaceSetup(t, "projversion", canceller)
		ref := projectref.ProjectRef{ProjectID: "proj-3b", NodeID: "node-1", RootID: task.RootID, RootInstance: "inst-1", Revision: 1}
		_, err := svc.EnsureProjectContext(ctx, EnsureProjectContextInput{
			RootID: task.RootID, Ref: ref, ContextKey: ProjectTaskContextKey(task.ID), TaskID: task.ID,
		})
		must(t, err, "EnsureProjectContext")
		row, err := store.RunflowNodeByID(ctx, nrID)
		must(t, err, "RunflowNodeByID")
		body := "项目决定版本变化后旧动作不得执行"
		now := time.Now().UTC()
		must(t, store.ProjectInterrupts().RecordPrepared(ctx, ProjectInterruptAction{
			RootID: task.RootID, TaskID: task.ID, DecisionID: "dec-projversion", ActionSeq: 1,
			ActionKind: string(RouterActionSendToNode), BodyHash: projectInterruptBodyHash(body),
			NodeID: "node-1", RunflowNodeID: nrID, SessionKey: row.SessionKey,
			BindingVersion: row.BindingVersion, ExecutionGen: row.ExecutionGen,
			TaskVersion: 0, ProjectDecisionVersion: 0, State: ProjectInterruptStatePrepared,
			CreatedAt: now, UpdatedAt: now,
		}), "RecordPrepared")
		own := NewProjectOwnership(store, "node-1", nil)
		if _, err := own.WriteProjectDecision(ctx, ref, ProjectDecisionWrite{
			RequestID: "req-3b-1", DecisionID: "pdec-3b-1", ExpectedVersion: 0, Kind: "test", PayloadJSON: `{}`,
		}); err != nil {
			t.Fatalf("WriteProjectDecision: %v", err)
		}
		dec := lcRaceDecision(task, "dec-projversion", lcRaceSend(nrID, body, "interrupt"))
		if err := act.ApplyRouteActions(ctx, dec); !errors.Is(err, ErrProjectInterruptStale) {
			t.Fatalf("apply err = %v, want ErrProjectInterruptStale", err)
		}
		if canceller.count() != 0 || lcRacePending(t, store, task.ID) != 0 {
			t.Fatalf("stale project action executed: interrupts=%d pending=%d", canceller.count(), lcRacePending(t, store, task.ID))
		}
	})

	t.Run("newer_unexplained_requirement_blocks_conflict", func(t *testing.T) {
		canceller := &lcRaceCanceller{}
		svc, store, act, task, nrID := lcRaceSetup(t, "conflict", canceller)
		canceller.onCancel = func(context.Context, RunflowNode) error {
			lcSettleTurn(t, svc, store, task, nrID, "turn-conflict-1")
			return nil
		}
		req, err := store.ProjectInstructions().RecordChange(ctx, ProjectInstructionInput{
			RootID: task.RootID, TaskID: task.ID, MessageID: "msg-new-1", IdempotencyKey: "clientmsg:new-1",
			Source: ProjectInstructionSourceUserMessage, Body: "只交付已有产物，禁止重算", At: time.Now().UTC(),
		})
		must(t, err, "RecordChange")
		dec := lcRaceDecision(task, "dec-conflict-old", lcRaceSend(nrID, "继续重算", "interrupt"))
		err = act.ApplyRouteActions(ctx, dec)
		if !errors.Is(err, ErrProjectInterruptConflict) {
			t.Fatalf("conflict err = %v, want ErrProjectInterruptConflict", err)
		}
		if canceller.count() != 0 || lcRacePending(t, store, task.ID) != 0 {
			t.Fatalf("conflicting action ran before judgement: interrupts=%d pending=%d", canceller.count(), lcRacePending(t, store, task.ID))
		}
		must(t, store.ProjectInstructions().MarkExplained(ctx, task.RootID, task.ID, req.Seq), "MarkExplained")
		must(t, act.ApplyRouteActions(ctx, dec), "apply after explained")
		if canceller.count() != 1 || lcRacePending(t, store, task.ID) != 1 {
			t.Fatalf("judged action effects: interrupts=%d pending=%d, want 1/1", canceller.count(), lcRacePending(t, store, task.ID))
		}
	})

	t.Run("active_generation_overrides_old_durable_settlement", func(t *testing.T) {
		canceller := &lcRaceCanceller{}
		svc, store, act, task, nrID := lcRaceSetup(t, "activegen", canceller)
		lcSettleTurn(t, svc, store, task, nrID, "turn-old-1")
		svc.SetProjectActiveTurnInspector(task.RootID, ProjectActiveTurnInspectorFunc(
			func(rootID, taskID, sessionKey string) (uint64, string, bool) {
				if rootID == task.RootID && taskID == task.ID && sessionKey == "sess-lc" {
					return 42, "turn-live-1", true
				}
				return 0, "", false
			}))
		canceller.onCancel = func(context.Context, RunflowNode) error {
			lcSettleTurn(t, svc, store, task, nrID, "turn-new-1")
			return nil
		}
		dec := lcRaceDecision(task, "dec-activegen", lcRaceSend(nrID, "新回合的纠偏", "interrupt"))
		must(t, act.ApplyRouteActions(ctx, dec), "apply live turn")
		if canceller.count() != 1 || lcRacePending(t, store, task.ID) != 1 {
			t.Fatalf("active turn effects: interrupts=%d pending=%d, want 1/1", canceller.count(), lcRacePending(t, store, task.ID))
		}
		rec, found, err := store.ProjectInterrupts().Get(ctx, task.RootID, task.ID, "dec-activegen", 1)
		must(t, err, "Get ledger")
		if !found || rec.DurableTurnID != "turn-new-1" || rec.ProcessGeneration <= 0 || rec.ActiveTurnToken != "42" {
			t.Fatalf("ledger = %+v found=%v, want durable turn-new-1 and distinct process generation/token", rec, found)
		}
	})

	t.Run("bounded_interrupt_unknown_effect_not_retried", func(t *testing.T) {
		oldTimeout := projectInterruptInterruptTimeout
		projectInterruptInterruptTimeout = 200 * time.Millisecond
		t.Cleanup(func() { projectInterruptInterruptTimeout = oldTimeout })
		canceller := &lcRaceCanceller{}
		_, store, act, task, nrID := lcRaceSetup(t, "timeout", canceller)
		canceller.onCancel = func(ctx context.Context, _ RunflowNode) error {
			<-ctx.Done()
			return ctx.Err()
		}
		dec := lcRaceDecision(task, "dec-timeout", lcRaceSend(nrID, "限时打断", "interrupt"))
		start := time.Now()
		err := act.ApplyRouteActions(ctx, dec)
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("bounded interrupt took %v, want < 1s", elapsed)
		}
		if !errors.Is(err, ErrProjectInterruptUnknown) {
			t.Fatalf("timeout err = %v, want ErrProjectInterruptUnknown", err)
		}
		err = act.ApplyRouteActions(ctx, dec)
		if !errors.Is(err, ErrProjectInterruptUnknown) {
			t.Fatalf("replay unknown err = %v, want ErrProjectInterruptUnknown", err)
		}
		if got := canceller.count(); got != 1 {
			t.Fatalf("unknown effect retried: interrupts=%d, want 1", got)
		}
		if got := lcRacePending(t, store, task.ID); got != 0 {
			t.Fatalf("unknown effect delivered: pending=%d, want 0", got)
		}
	})

	t.Run("settlement_wait_timeout_reconciles_after_settlement", func(t *testing.T) {
		oldSettle := projectInterruptSettleTimeout
		projectInterruptSettleTimeout = 150 * time.Millisecond
		t.Cleanup(func() { projectInterruptSettleTimeout = oldSettle })
		canceller := &lcRaceCanceller{}
		svc, store, act, task, nrID := lcRaceSetup(t, "late-settle", canceller)
		dec := lcRaceDecision(task, "dec-late-settle", lcRaceSend(nrID, "等结算后再投", "interrupt"))
		if err := act.ApplyRouteActions(ctx, dec); !errors.Is(err, ErrProjectInterruptUnknown) {
			t.Fatalf("settlement timeout err = %v, want ErrProjectInterruptUnknown", err)
		}
		if canceller.count() != 1 || lcRacePending(t, store, task.ID) != 0 {
			t.Fatalf("after settlement timeout: interrupts=%d pending=%d", canceller.count(), lcRacePending(t, store, task.ID))
		}
		lcSettleTurn(t, svc, store, task, nrID, "turn-late-1")
		must(t, act.ApplyRouteActions(ctx, dec), "replay after settlement")
		if canceller.count() != 1 {
			t.Fatalf("settlement replay retried interrupt: calls=%d, want 1", canceller.count())
		}
		if got := lcRacePending(t, store, task.ID); got != 1 {
			t.Fatalf("pending after reconciled settlement = %d, want 1", got)
		}
		rec, found, err := store.ProjectInterrupts().Get(ctx, task.RootID, task.ID, "dec-late-settle", 1)
		must(t, err, "Get ledger")
		if !found || rec.State != ProjectInterruptStateDelivered || rec.DurableTurnID != "turn-late-1" {
			t.Fatalf("ledger after reconcile = %+v found=%v", rec, found)
		}
	})

	t.Run("worker_reverse_request_waits_behind_router_turn", func(t *testing.T) {
		f := newCoordinateFixture(t, RouterModeCoordinate)
		f.stopLoop(t)
		agent := &lcBlockingRouterAgent{entered: make(chan struct{}), release: make(chan struct{})}
		f.svc.SetRouterAgent(agent)
		msg, created, err := f.store.MessageQueue().Enqueue(ctx, QueuedMessage{
			ID: "msg-reverse-1", RootID: f.root.ID, TaskID: "task-1", TargetKind: MessageTargetRouter,
			State: MessageStateQueued, Body: "原始用户要求", IdempotencyKey: "taskmsg:reverse-1",
		})
		must(t, err, "Enqueue user message")
		if !created {
			t.Fatal("message not created")
		}
		f.router.Enqueue(RouterTrigger{
			Kind: RouterTriggerUserMessage, TaskID: "task-1", RootID: f.root.ID,
			TurnID: "msg:" + msg.ID, Mode: RouterModeCoordinate,
			UserMessage: &RouterUserMessage{ID: msg.ID, Body: "原始用户要求", At: time.Now().UTC()},
		})
		select {
		case <-agent.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("router turn did not enter")
		}
		_, err = f.svc.AppendWorkerRequestEvent(ctx, f.root.ID, "task-1", "", "act-worker-reverse", WorkerRequestPayload{
			WorkerSessionKey: "sess-w", RequestedAction: "retry_node", Reason: "worker 反向要求",
		})
		must(t, err, "AppendWorkerRequestEvent")
		lcWaitCondition(t, "worker request enqueued behind active router turn", func() bool {
			lane := f.router.lane("task-1")
			lane.mu.Lock()
			defer lane.mu.Unlock()
			return len(lane.queue) > 0
		})
		if strings.Contains(agent.prompts[0], "worker 反向要求") && agent.promptCount() > 1 {
			t.Fatal("worker request preempted active router turn")
		}
		if got := agent.promptCount(); got != 1 {
			t.Fatalf("router prompts while active turn blocked = %d, want 1", got)
		}
		close(agent.release)
		waitRouterLaneIdle(t, f.router, "task-1", false)
		if got := agent.promptCount(); got != 2 {
			t.Fatalf("router prompts after active turn finished = %d, want 2", got)
		}
		agent.mu.Lock()
		first, second := agent.prompts[0], agent.prompts[1]
		agent.mu.Unlock()
		if !strings.Contains(first, "原始用户要求") {
			t.Fatalf("first prompt lost original user requirement")
		}
		if !strings.Contains(second, "worker 反向要求") && !strings.Contains(second, "worker_request") {
			t.Fatalf("second turn is not the worker request: %s", second)
		}
	})
}

func TestLCInterruptRaceReplayInFlight(t *testing.T) {
	ctx := context.Background()
	for _, state := range []string{ProjectInterruptStateExecuting, ProjectInterruptStateInterrupting, ProjectInterruptStateAwaitingSettlement, ProjectInterruptStateDelivering} {
		t.Run(state, func(t *testing.T) {
			cancel := &lcRaceCanceller{}
			_, store, act, task, nrID := lcRaceSetup(t, state, cancel)
			row, err := store.RunflowNodeByID(ctx, nrID)
			must(t, err, "load node")
			action := RouterAction{Seq: 1, Kind: RouterActionInterruptNode, RunflowNodeID: nrID, Reason: "停止"}
			dec := lcRaceDecision(task, "dec-flight", action)
			must(t, store.ProjectInterrupts().RecordPrepared(ctx, ProjectInterruptAction{
				RootID: task.RootID, TaskID: task.ID, DecisionID: dec.ID, ActionSeq: 1, ActionKind: string(action.Kind),
				BodyHash: projectInterruptBodyHash(""), NodeID: row.NodeID, RunflowNodeID: nrID, SessionKey: row.SessionKey,
				BindingVersion: row.BindingVersion, ExecutionGen: row.ExecutionGen, State: state,
			}), "restore ledger")
			if err := act.ApplyRouteActions(ctx, dec); !errors.Is(err, ErrProjectInterruptUnknown) || cancel.count() != 0 {
				t.Fatalf("replayed %s: interrupts=%d err=%v", state, cancel.count(), err)
			}
		})
	}
}
