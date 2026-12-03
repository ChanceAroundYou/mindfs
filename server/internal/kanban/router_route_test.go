package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ── P1 Router：route 模式真正接管 ─────────────────────────────────────
//
// 用户要求（2026-11-17）：Router 不再只是记录 shadow 样本，而是成为工头——
// 用户留言先交给 Router，由它决定回一句话、直连 agent、开 workflow、提问还是
// 静默；Router 不可用/给出非法动作时才回落到旧路径。

type scriptedRouterCall struct {
	tool string
	args map[string]any
}

// scriptedRouterAgent 按脚本顺序调用 Router 写入工具，走真实工具收集/校验链路。
type scriptedRouterAgent struct {
	mu    sync.Mutex
	calls []scriptedRouterCall
	// steps 非空时按回合依次取脚本（用于校验失败后的修复回合）；
	// 用完后回落到 calls，既有用例不受影响。
	steps    [][]scriptedRouterCall
	turn     int
	err      error
	final    string
	sessions []string
	// sessionKeys 非空时按回合返回不同的会话键（用于验证修复回合换了会话后的回写）。
	sessionKeys []string
}

func (a *scriptedRouterAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.mu.Lock()
	calls := append([]scriptedRouterCall(nil), a.calls...)
	if a.turn < len(a.steps) {
		calls = append([]scriptedRouterCall(nil), a.steps[a.turn]...)
	}
	sessionKey := "router-route-test"
	if a.turn < len(a.sessionKeys) && a.sessionKeys[a.turn] != "" {
		sessionKey = a.sessionKeys[a.turn]
	}
	a.turn++
	err := a.err
	final := a.final
	a.sessions = append(a.sessions, req.SessionKey)
	a.mu.Unlock()
	if err != nil {
		return RouterAgentResult{}, err
	}
	for _, call := range calls {
		var spec *RouterToolSpec
		for i := range req.Tools {
			if req.Tools[i].Name == call.tool {
				spec = &req.Tools[i]
				break
			}
		}
		if spec == nil {
			return RouterAgentResult{}, errors.New("tool not exposed: " + call.tool)
		}
		raw, err := json.Marshal(call.args)
		if err != nil {
			return RouterAgentResult{}, err
		}
		if _, err := spec.Handler(ctx, raw); err != nil {
			return RouterAgentResult{}, err
		}
	}
	if final == "" && len(calls) == 0 {
		final = "空回合"
	}
	return RouterAgentResult{
		SessionKey: sessionKey,
		FinalText:  final,
		Meta:       RouterTurnMeta{FinalText: final, PromptTokens: 11, CompletionTokens: 5},
	}, nil
}

func (a *scriptedRouterAgent) CloseRouterSession(context.Context, string, string) error { return nil }

type routeFixture struct {
	svc        *Service
	rootID     string
	store      *TaskStore
	activity   *ActivityService
	workflows  *WorkflowStore
	agent      *scriptedRouterAgent
	direct     *fakeDirectExecutor
	nodeRunner *scriptedWorkflowNodeRunner
	router     *RouterService
}

func newRouteFixture(t *testing.T, mode RouterMode) *routeFixture {
	t.Helper()
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	if _, err := store.CreateTask(ctx, Task{ID: "task-1", RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: "task-1-event", TaskID: "task-1", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	workflows := newWorkflowStore(t.TempDir())
	for _, id := range []string{"workflow-debug", "workflow-feature"} {
		node := wfNode("agent-1", NodeKindAgent)
		node.Params["prompt"] = "执行任务"
		if _, err := workflows.CreateDraft(ctx, id, "", "tester", wfDef(node)); err != nil {
			t.Fatalf("CreateDraft(%s): %v", id, err)
		}
		if _, err := workflows.PublishDraft(ctx, id, "r1", "tester"); err != nil {
			t.Fatalf("PublishDraft(%s): %v", id, err)
		}
	}
	svc.Workflows = workflows
	agent := &scriptedRouterAgent{}
	direct := &fakeDirectExecutor{reply: "agent 直连回复", done: make(chan struct{})}
	nodeRunner := &scriptedWorkflowNodeRunner{outcomes: []WorkflowNodeResult{{Outcome: WorkflowNodeDone}}}
	svc.SetRouterConfig(RouterConfig{Mode: mode, IdleClose: time.Hour})
	svc.SetRouterAgent(agent)
	svc.SetDirectExecutor(direct)
	svc.SetWorkflowNodeRunner(nodeRunner)
	router := svc.RouterServiceForRoot(root.ID)
	t.Cleanup(router.Close)
	// Close 只停坐标循环，不排空 lane；lane 里的回合仍会写任务库，必须在 TempDir
	// 清理前有界等它收尾，否则 RemoveAll 与建库目录竞争，偶发「directory not empty」。
	t.Cleanup(func() { waitRouterLaneIdle(t, router, "task-1", false) })
	activity, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	return &routeFixture{svc: svc, rootID: root.ID, store: store, activity: activity, workflows: workflows, agent: agent, direct: direct, nodeRunner: nodeRunner, router: router}
}

func (f *routeFixture) waitDecision(t *testing.T, status RouterDecisionStatus) *RouterDecision {
	t.Helper()
	var last *RouterDecision
	waitForCondition(t, func() bool {
		decisions, err := NewRouterStore(f.store.db).ListDecisions(context.Background(), "task-1", 10, time.Time{})
		if err != nil || len(decisions) != 1 {
			return false
		}
		last = decisions[0]
		return last.Status == status
	})
	if last == nil {
		t.Fatal("no router decision recorded")
	}
	return last
}

func (f *routeFixture) reloadActivity(t *testing.T, id string) *TaskActivity {
	t.Helper()
	act, err := NewActivityStore(f.store.db).Get(context.Background(), id)
	if err != nil {
		t.Fatalf("load activity %s: %v", id, err)
	}
	return act
}

func (f *routeFixture) runs(t *testing.T) []*WorkflowRun {
	t.Helper()
	runs, err := f.store.ListWorkflowRunsForTask(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("ListWorkflowRunsForTask: %v", err)
	}
	return runs
}

type replayCountingDirectExecutor struct {
	mu     sync.Mutex
	bodies []string
	done   chan struct{}
}

func (e *replayCountingDirectExecutor) RunDirectActivity(_ context.Context, _ Task, body string) (string, error) {
	e.mu.Lock()
	e.bodies = append(e.bodies, body)
	if body == "perform work" && e.done != nil {
		close(e.done)
		e.done = nil
	}
	e.mu.Unlock()
	return "done", nil
}

func (e *replayCountingDirectExecutor) count(body string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, got := range e.bodies {
		if got == body {
			n++
		}
	}
	return n
}

func TestRuntimeRouteMessageAgentReplayStartsOnlyOnce(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	userAct, _, err := f.activity.CreateUserActivity(ctx, "task-1", "source", CommentWorkflowChoiceDisabled, nil)
	if err != nil {
		t.Fatal(err)
	}
	direct := &replayCountingDirectExecutor{done: make(chan struct{})}
	f.activity.SetDirectExecutor(direct)
	decision := &RouterDecision{
		ID: "decision-runtime-agent", TaskID: "task-1", RootID: f.rootID,
		UserActivityID: userAct.ID,
		TriggerKind:    RouterTriggerRunSettled, TriggerRef: "run-source", TurnID: "turn-runtime-agent",
		Status: RouterDecisionApplying, Actions: []RouterAction{{Seq: 0, Kind: RouterActionMessageAgent, Body: "perform work"}},
	}
	store := NewRouterStore(f.store.db)
	if err := store.InsertDecision(ctx, decision); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateDecisionResult(ctx, decision.ID, decision.Status, decision.Actions, decision.RouterSessionKey, decision.Agreement, decision.Error, decision.LatencyMS, decision.PromptTokens, decision.CompletionTokens); err != nil {
		t.Fatal(err)
	}
	apply := func() {
		t.Helper()
		loaded, err := store.DecisionByTurn(ctx, decision.TaskID, decision.TurnID)
		if err != nil {
			t.Fatal(err)
		}
		// 真实运行期路径没有 placeholder；启动回复行由确定性 effect ID 复用。
		if loaded.PlaceholderActivityID != "" {
			t.Fatalf("placeholder = %q, want empty runtime path", loaded.PlaceholderActivityID)
		}
		if err := f.activity.ApplyRouteActions(ctx, loaded); err != nil {
			t.Fatal(err)
		}
	}
	apply()
	select {
	case <-direct.done:
	case <-time.After(2 * time.Second):
		t.Fatal("direct Agent did not start")
	}
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatal(err)
	}
	effectID := routeEffectActivityID(decision, decision.Actions[0])
	if effectID == "" {
		t.Fatal("runtime effect id empty")
	}
	visible := f.reloadActivity(t, effectID)
	if visible.RouterDecisionID != decision.ID || visible.Ordinal != 0 {
		t.Fatalf("deterministic activity = %+v, want decision/seq binding", visible)
	}
	// 外部启动已发生、applied_seq 尚未推进时的重放。
	if _, err := f.store.db.ExecContext(ctx, `UPDATE router_decisions SET status=?,applied_seq=0 WHERE id=?`, RouterDecisionApplying, decision.ID); err != nil {
		t.Fatal(err)
	}
	apply()
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if got := direct.count("perform work"); got != 1 {
		t.Fatalf("direct starts = %d, want exactly one", got)
	}
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatal(err)
	}
	effect, err := store.RouteLaunchEffect(ctx, decision.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !effect.Started || effect.Kind != string(RouterActionMessageAgent) {
		t.Fatalf("launch effect = %+v, want started message_agent", effect)
	}
}

func TestRuntimeRouteWorkflowReplayStartsOnlyOnce(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	userAct, _, err := f.activity.CreateUserActivity(ctx, "task-1", "source", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatal(err)
	}
	decision := &RouterDecision{
		ID: "decision-runtime-workflow", TaskID: "task-1", RootID: f.rootID,
		UserActivityID: userAct.ID,
		TriggerKind:    RouterTriggerRunSettled, TriggerRef: "run-source", TurnID: "turn-runtime-workflow",
		Status: RouterDecisionApplying, Actions: []RouterAction{{Seq: 0, Kind: RouterActionRunWorkflow, WorkflowID: "workflow-debug"}},
	}
	store := NewRouterStore(f.store.db)
	if err := store.InsertDecision(ctx, decision); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateDecisionResult(ctx, decision.ID, decision.Status, decision.Actions, decision.RouterSessionKey, decision.Agreement, decision.Error, decision.LatencyMS, decision.PromptTokens, decision.CompletionTokens); err != nil {
		t.Fatal(err)
	}
	apply := func() {
		t.Helper()
		loaded, err := store.DecisionByTurn(ctx, decision.TaskID, decision.TurnID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.PlaceholderActivityID != "" {
			t.Fatalf("placeholder = %q, want empty runtime path", loaded.PlaceholderActivityID)
		}
		if err := f.activity.ApplyRouteActions(ctx, loaded); err != nil {
			t.Fatal(err)
		}
	}
	apply()
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.WaitWorkflowRunIdle(ctx, f.rootID, "task-1"); err != nil {
		t.Fatal(err)
	}
	if runs := f.runs(t); len(runs) != 1 {
		t.Fatalf("workflow runs = %d, want exactly one", len(runs))
	} else {
		visible := f.reloadActivity(t, routeEffectActivityID(decision, decision.Actions[0]))
		if visible.RunID != runs[0].ID {
			t.Fatalf("deterministic activity run = %q, want %q", visible.RunID, runs[0].ID)
		}
	}
	if f.nodeRunner.runCalls != 1 {
		t.Fatalf("workflow executor runs = %d, want exactly one", f.nodeRunner.runCalls)
	}
	// Simulate a crash after the run/executor started but before the applied-sequence cursor advanced.
	if _, err := f.store.db.ExecContext(ctx, `UPDATE router_decisions SET status=?,applied_seq=0 WHERE id=?`, RouterDecisionApplying, decision.ID); err != nil {
		t.Fatal(err)
	}
	apply()
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.WaitWorkflowRunIdle(ctx, f.rootID, "task-1"); err != nil {
		t.Fatal(err)
	}
	if runs := f.runs(t); len(runs) != 1 {
		t.Fatalf("workflow runs after replay = %d, want exactly one", len(runs))
	}
	if f.nodeRunner.runCalls != 1 {
		t.Fatalf("workflow executor runs after replay = %d, want exactly one", f.nodeRunner.runCalls)
	}
	effect, err := store.RouteLaunchEffect(ctx, decision.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !effect.Started || effect.Kind != string(RouterActionRunWorkflow) || effect.RunID == "" {
		t.Fatalf("launch effect = %+v, want started run_workflow with run id", effect)
	}
}

// started 只是「启动已交给执行器」，不能顶替 Run/会话的完成判定，也不能回写
// 决策状态或 applied_seq；pending 记录在副作用真正启动前被崩溃打断时可重试。
func TestRouterLaunchEffectTracksDispatchNotCompletion(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	store := NewRouterStore(f.store.db)
	decision := &RouterDecision{
		ID: "decision-launch-ledger", TaskID: "task-1", RootID: f.rootID,
		TriggerKind: RouterTriggerRunSettled, TriggerRef: "run-source", TurnID: "turn-launch-ledger",
		Status: RouterDecisionApplying, Actions: []RouterAction{{Seq: 2, Kind: RouterActionMessageAgent, Body: "perform work"}},
	}
	if err := store.InsertDecision(ctx, decision); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginRouteLaunch(ctx, decision.ID, string(RouterActionMessageAgent), 2); err != nil {
		t.Fatal(err)
	}
	pending, err := store.RouteLaunchEffect(ctx, decision.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if pending.Started || pending.CreatedAt.IsZero() || !pending.StartedAt.IsZero() {
		t.Fatalf("pending effect = %+v, want created but not started", pending)
	}
	if _, err := store.RouteLaunchEffect(ctx, decision.ID, 3); !errors.Is(err, ErrRouterLaunchEffectNotFound) {
		t.Fatalf("missing seq error = %v, want ErrRouterLaunchEffectNotFound", err)
	}
	if err := store.MarkRouteLaunchStarted(ctx, decision.ID, 2, "act-launch", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginRouteLaunch(ctx, decision.ID, string(RouterActionMessageAgent), 2); err != nil {
		t.Fatal(err)
	}
	started, err := store.RouteLaunchEffect(ctx, decision.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !started.Started || started.StartedAt.IsZero() || started.ActivityID != "act-launch" {
		t.Fatalf("started effect = %+v, want durable started ref", started)
	}
	loaded, err := store.DecisionByTurn(ctx, decision.TaskID, decision.TurnID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != RouterDecisionApplying || loaded.AppliedSeq != 0 {
		t.Fatalf("decision = %+v, want unchanged applying/applied_seq=0", loaded)
	}
}

func TestRouterLaunchNotMarkedStartedWhenGateRejects(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	decision := &RouterDecision{
		ID: "decision-launch-rejected", TaskID: "task-1", RootID: f.rootID,
		TriggerKind: RouterTriggerRunSettled, TriggerRef: "run-source", TurnID: "turn-launch-rejected",
		Status: RouterDecisionApplying, Actions: []RouterAction{{Seq: 0, Kind: RouterActionMessageAgent, Body: "perform work"}},
	}
	begun, err := f.activity.dispatchRouteLaunchOnce(ctx, decision, decision.Actions[0], func() (*TaskActivity, error) {
		return &TaskActivity{ID: "act-gate-rejected", TaskID: "task-1", Status: ActivityStatusFailed}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if begun == nil || begun.Status != ActivityStatusFailed {
		t.Fatalf("begun = %+v, want failed activity", begun)
	}
	effect, err := NewRouterStore(f.store.db).RouteLaunchEffect(ctx, decision.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if effect.Started {
		t.Fatalf("effect = %+v, gate rejection must stay pending for retry", effect)
	}
}

// TestRouterLaunchConcurrentDispatchLaunchesOnce 证明同一 (decision, seq) 的两次
// 并发启动只真正交付一次。两个 goroutine 同时进入 dispatchRouteLaunchOnce，获胜者
// 在 launch 闭包里被卡住；没有逐键锁时两者都会通过「未启动」证据检查并各自启动。
func TestRouterLaunchConcurrentDispatchLaunchesOnce(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	decision := &RouterDecision{
		ID: "decision-launch-concurrent", TaskID: "task-1", RootID: f.rootID,
		TriggerKind: RouterTriggerRunSettled, TriggerRef: "run-source", TurnID: "turn-launch-concurrent",
		Status: RouterDecisionApplying, Actions: []RouterAction{{Seq: 0, Kind: RouterActionMessageAgent, Body: "perform work"}},
	}
	var launches int32
	firstEntered := make(chan struct{})
	secondEntered := make(chan struct{})
	var firstOnce, secondOnce sync.Once
	launch := func() (*TaskActivity, error) {
		n := atomic.AddInt32(&launches, 1)
		firstOnce.Do(func() { close(firstEntered) })
		if n == 1 {
			// 卡住获胜者，给第二个调用者足够的窗口去抢「未启动」证据检查。
			// 逐键锁生效时第二个调用者会阻塞在锁上，只能等这里的超时。
			select {
			case <-secondEntered:
			case <-time.After(time.Second):
			}
		} else {
			secondOnce.Do(func() { close(secondEntered) })
		}
		return &TaskActivity{ID: "act-concurrent", TaskID: "task-1", Status: ActivityStatusRunning}, nil
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.activity.dispatchRouteLaunchOnce(ctx, decision, decision.Actions[0], launch)
			errs <- err
		}()
	}
	select {
	case <-firstEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("first dispatch never entered launch")
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent dispatch error: %v", err)
		}
	}
	if got := atomic.LoadInt32(&launches); got != 1 {
		t.Fatalf("concurrent dispatch launched %d times, want exactly 1", got)
	}
	effect, err := NewRouterStore(f.store.db).RouteLaunchEffect(ctx, decision.ID, 0)
	if err != nil {
		t.Fatalf("RouteLaunchEffect: %v", err)
	}
	if !effect.Started || effect.ActivityID != "act-concurrent" {
		t.Fatalf("effect = %+v, want started with winner refs", effect)
	}
}

// TestRouterLaunchFailedGateIsNotEvidenceAndRetries 证明闸门拒绝留下的 failed
// 活动不会被当成「已启动」证据：意图仍是 pending，下一次派发必须重新交付启动。
func TestRouterLaunchFailedGateIsNotEvidenceAndRetries(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	decision := &RouterDecision{
		ID: "decision-launch-gate-retry", TaskID: "task-1", RootID: f.rootID,
		TriggerKind: RouterTriggerRunSettled, TriggerRef: "run-source", TurnID: "turn-launch-gate-retry",
		Status: RouterDecisionApplying, Actions: []RouterAction{{Seq: 0, Kind: RouterActionMessageAgent, Body: "perform work"}},
	}
	action := decision.Actions[0]
	store := NewRouterStore(f.store.db)
	// 模拟上一次尝试：意图已登记，活动在闸门处失败成 failed，但从未真正交付。
	if _, err := store.BeginRouteLaunch(ctx, decision.ID, string(action.Kind), action.Seq); err != nil {
		t.Fatalf("BeginRouteLaunch: %v", err)
	}
	effectID := routeEffectActivityID(decision, action)
	if err := f.activity.activities.Insert(ctx, &TaskActivity{
		ID: effectID, TaskID: "task-1", Type: ActivityTypeAgentReply, Role: RoleAgent,
		Status: ActivityStatusFailed, RouterDecisionID: decision.ID,
	}); err != nil {
		t.Fatalf("insert failed gate activity: %v", err)
	}
	launched := 0
	begun, err := f.activity.dispatchRouteLaunchOnce(ctx, decision, action, func() (*TaskActivity, error) {
		launched++
		return &TaskActivity{ID: effectID, TaskID: "task-1", Status: ActivityStatusRunning}, nil
	})
	if err != nil {
		t.Fatalf("dispatch retry: %v", err)
	}
	if launched != 1 {
		t.Fatalf("failed gate must not count as evidence; launched=%d want 1", launched)
	}
	if begun == nil || begun.Status != ActivityStatusRunning {
		t.Fatalf("begun = %+v, want running after retry", begun)
	}
	effect, err := store.RouteLaunchEffect(ctx, decision.ID, action.Seq)
	if err != nil {
		t.Fatalf("RouteLaunchEffect: %v", err)
	}
	if !effect.Started {
		t.Fatalf("effect = %+v, want started after successful retry", effect)
	}
}

// TestRouterLaunchBeginRejectsKindMismatch 钉住 Begin 的 won/retryable/类型冲突语义。
func TestRouterLaunchBeginRejectsKindMismatch(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	store := NewRouterStore(f.store.db)
	won, err := store.BeginRouteLaunch(ctx, "decision-kind-mismatch", string(RouterActionMessageAgent), 0)
	if err != nil || !won {
		t.Fatalf("first begin = won %v err %v, want won=true nil", won, err)
	}
	won, err = store.BeginRouteLaunch(ctx, "decision-kind-mismatch", string(RouterActionMessageAgent), 0)
	if err != nil || won {
		t.Fatalf("repeat begin = won %v err %v, want retryable won=false nil", won, err)
	}
	if _, err := store.BeginRouteLaunch(ctx, "decision-kind-mismatch", string(RouterActionRunWorkflow), 0); !errors.Is(err, ErrRouterLaunchKindMismatch) {
		t.Fatalf("same key different kind error = %v, want ErrRouterLaunchKindMismatch", err)
	}
	effect, err := store.RouteLaunchEffect(ctx, "decision-kind-mismatch", 0)
	if err != nil {
		t.Fatalf("RouteLaunchEffect: %v", err)
	}
	if effect.Kind != string(RouterActionMessageAgent) || effect.Started {
		t.Fatalf("effect = %+v, want original unstarted message_agent row", effect)
	}
}

// TestRouterLaunchMarkIsMonotonicAndDoesNotClobber 证明 Mark 单调：started 只前进，
// 先到的 activity/run 引用不会被后到的慢调用者覆盖。
func TestRouterLaunchMarkIsMonotonicAndDoesNotClobber(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	store := NewRouterStore(f.store.db)
	const decisionID = "decision-mark-noclobber"
	if _, err := store.BeginRouteLaunch(ctx, decisionID, string(RouterActionMessageAgent), 0); err != nil {
		t.Fatalf("BeginRouteLaunch: %v", err)
	}
	if err := store.MarkRouteLaunchStarted(ctx, decisionID, 0, "act-winner", "run-winner"); err != nil {
		t.Fatalf("first mark: %v", err)
	}
	// 迟到的调用者带着不同引用，绝不能覆盖先到的获胜证据。
	if err := store.MarkRouteLaunchStarted(ctx, decisionID, 0, "act-loser", "run-loser"); err != nil {
		t.Fatalf("second mark: %v", err)
	}
	effect, err := store.RouteLaunchEffect(ctx, decisionID, 0)
	if err != nil {
		t.Fatalf("RouteLaunchEffect: %v", err)
	}
	if !effect.Started || effect.ActivityID != "act-winner" || effect.RunID != "run-winner" {
		t.Fatalf("effect = %+v, want winner refs preserved", effect)
	}
	if err := store.MarkRouteLaunchStarted(ctx, "decision-mark-missing", 0, "a", "r"); !errors.Is(err, ErrRouterLaunchEffectNotFound) {
		t.Fatalf("mark missing error = %v, want ErrRouterLaunchEffectNotFound", err)
	}
}

// TestRouterRunWorkflowPreRunFailureFailsPlaceholder 钉住启动前失败补偿：版本解析
// 失败时不能把刚建出的 pending 旁白永久留在对话里，而要写回失败原因；同时账本
// 仍是未启动意图，重放可以重试。
func TestRouterRunWorkflowPreRunFailureFailsPlaceholder(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	userAct, _, err := f.activity.CreateUserActivity(ctx, "task-1", "source", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatal(err)
	}
	decision := &RouterDecision{
		ID: "decision-workflow-prerun", TaskID: "task-1", RootID: f.rootID,
		TriggerKind: RouterTriggerRunSettled, TriggerRef: "run-source", TurnID: "turn-workflow-prerun",
		Status:  RouterDecisionApplying,
		Actions: []RouterAction{{Seq: 0, Kind: RouterActionRunWorkflow, WorkflowID: "workflow-missing", Body: "run it"}},
	}
	action := decision.Actions[0]
	if err := f.activity.applyRouteRunWorkflow(ctx, decision, task, userAct, &routeApplyState{}, action); err == nil {
		t.Fatal("pre-run version failure should surface as an error")
	}
	effectID := routeEffectActivityID(decision, action)
	act, err := f.activity.activities.Get(ctx, effectID)
	if err != nil {
		t.Fatalf("load narration activity: %v", err)
	}
	if act.Status == ActivityStatusPending {
		t.Fatalf("narration activity left pending after pre-run failure: %+v", act)
	}
	if act.Status != ActivityStatusFailed {
		t.Fatalf("narration status = %q, want failed", act.Status)
	}
	effect, err := NewRouterStore(f.store.db).RouteLaunchEffect(ctx, decision.ID, action.Seq)
	if err != nil {
		t.Fatalf("RouteLaunchEffect: %v", err)
	}
	if effect.Started {
		t.Fatalf("effect = %+v, want pending intent (not started)", effect)
	}
	// failed 不算启动证据，重放仍可重试。
	dispatched, err := f.activity.routeLaunchDispatched(ctx, decision, action)
	if err != nil {
		t.Fatalf("routeLaunchDispatched: %v", err)
	}
	if dispatched {
		t.Fatal("failed pre-run narration must not count as dispatch evidence")
	}
}

func TestRuntimeRoutePendingAgentLaunchRecoversByEvidence(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	userAct, _, err := f.activity.CreateUserActivity(ctx, "task-1", "source", CommentWorkflowChoiceDisabled, nil)
	if err != nil {
		t.Fatal(err)
	}
	direct := &replayCountingDirectExecutor{done: make(chan struct{})}
	f.activity.SetDirectExecutor(direct)
	store := NewRouterStore(f.store.db)
	decision := &RouterDecision{
		ID: "decision-agent-pending", TaskID: "task-1", RootID: f.rootID, UserActivityID: userAct.ID,
		TriggerKind: RouterTriggerRunSettled, TriggerRef: "run-source", TurnID: "turn-agent-pending",
		Status: RouterDecisionApplying, Actions: []RouterAction{{Seq: 0, Kind: RouterActionMessageAgent, Body: "perform work"}},
	}
	if err := store.InsertDecision(ctx, decision); err != nil {
		t.Fatal(err)
	}
	// 崩溃发生在登记启动意图之后、真正交付执行器之前：pending 行不能吞掉副作用。
	if _, err := store.BeginRouteLaunch(ctx, decision.ID, string(RouterActionMessageAgent), 0); err != nil {
		t.Fatal(err)
	}
	if err := f.activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatal(err)
	}
	select {
	case <-direct.done:
	case <-time.After(2 * time.Second):
		t.Fatal("pending launch did not retry")
	}
	if got := direct.count("perform work"); got != 1 {
		t.Fatalf("direct starts after pending replay = %d, want one", got)
	}
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatal(err)
	}
	// 崩溃发生在启动之后、记账之前：活动已离开 pending，重放只能跳过。
	if _, err := f.store.db.ExecContext(ctx, `UPDATE router_launch_effects SET started=0 WHERE decision_id=? AND seq=0`, decision.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE router_decisions SET status=?,applied_seq=0 WHERE id=?`, RouterDecisionApplying, decision.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if got := direct.count("perform work"); got != 1 {
		t.Fatalf("direct starts after started-less replay = %d, want one", got)
	}
}

func TestRuntimeRoutePendingWorkflowLaunchRecoversByRunLink(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	userAct, _, err := f.activity.CreateUserActivity(ctx, "task-1", "source", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewRouterStore(f.store.db)
	decision := &RouterDecision{
		ID: "decision-workflow-pending", TaskID: "task-1", RootID: f.rootID, UserActivityID: userAct.ID,
		TriggerKind: RouterTriggerRunSettled, TriggerRef: "run-source", TurnID: "turn-workflow-pending",
		Status: RouterDecisionApplying, Actions: []RouterAction{{Seq: 0, Kind: RouterActionRunWorkflow, WorkflowID: "workflow-debug"}},
	}
	if err := store.InsertDecision(ctx, decision); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginRouteLaunch(ctx, decision.ID, string(RouterActionRunWorkflow), 0); err != nil {
		t.Fatal(err)
	}
	if err := f.activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.WaitWorkflowRunIdle(ctx, f.rootID, "task-1"); err != nil {
		t.Fatal(err)
	}
	if len(f.runs(t)) != 1 || f.nodeRunner.runCalls != 1 {
		t.Fatalf("pending retry produced runs=%d executor=%d, want 1/1", len(f.runs(t)), f.nodeRunner.runCalls)
	}
	// Run 链接先落库、started 记账后写；把 started 回退模拟两者之间的崩溃。
	if _, err := f.store.db.ExecContext(ctx, `UPDATE router_launch_effects SET started=0 WHERE decision_id=? AND seq=0`, decision.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE router_decisions SET status=?,applied_seq=0 WHERE id=?`, RouterDecisionApplying, decision.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.WaitWorkflowRunIdle(ctx, f.rootID, "task-1"); err != nil {
		t.Fatal(err)
	}
	if runs := f.runs(t); len(runs) != 1 {
		t.Fatalf("workflow runs after started-less replay = %d, want one", len(runs))
	}
	if f.nodeRunner.runCalls != 1 {
		t.Fatalf("workflow executor after started-less replay = %d, want one", f.nodeRunner.runCalls)
	}
}

func TestRouterRouteSayRepliesWithoutLegacyDispatch(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{{tool: "router_say", args: map[string]any{"body": "收到，我先梳理一下"}}}
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "帮我改登录", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	if placeholder == nil || placeholder.Status != ActivityStatusPending {
		t.Fatalf("placeholder = %#v, want a pending agent activity", placeholder)
	}
	decision := f.waitDecision(t, RouterDecisionApplied)
	if placeholder.ID != decision.PlaceholderActivityID {
		t.Fatalf("placeholder id = %q, decision placeholder = %q", placeholder.ID, decision.PlaceholderActivityID)
	}
	if decision.Agreement != RouterAgreementNoRouter || decision.LegacyAction != nil {
		t.Fatalf("route decision kept shadow fields: agreement=%q legacy=%#v", decision.Agreement, decision.LegacyAction)
	}
	act := f.reloadActivity(t, placeholder.ID)
	if act.Status != ActivityStatusCompleted || act.Body != "收到，我先梳理一下" {
		t.Fatalf("applied say = status %q body %q", act.Status, act.Body)
	}
	// 回了话就是「等人看」：任务头停在待审核，不能退回未开始（任务 #87）。
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusWaitingUser {
		t.Fatalf("task status = %q, want waiting_user after a router say", task.Status)
	}
	if runs := f.runs(t); len(runs) != 0 {
		t.Fatalf("route say started legacy runs: %#v", runs)
	}
	select {
	case <-f.direct.done:
		t.Fatal("say must not start a direct agent turn")
	default:
	}
	decisions, err := NewRouterStore(f.store.db).ListDecisions(ctx, "task-1", 10, time.Time{})
	if err != nil || len(decisions) != 1 {
		t.Fatalf("decisions = %d err=%v", len(decisions), err)
	}
	if decisions[0].AppliedSeq != 1 {
		t.Fatalf("applied_seq = %d, want 1", decisions[0].AppliedSeq)
	}
}

func TestRouterRouteRunWorkflowStartsRunWithPlaceholder(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_run_workflow",
		args: map[string]any{"workflow_id": "workflow-feature", "reason": "多步骤需求"},
	}}
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "做一个设置页", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	decision := f.waitDecision(t, RouterDecisionApplied)
	if len(decision.Actions) != 1 || decision.Actions[0].Kind != RouterActionRunWorkflow {
		t.Fatalf("actions = %#v", decision.Actions)
	}
	runs := f.runs(t)
	if len(runs) != 1 {
		t.Fatalf("runs = %d, want 1", len(runs))
	}
	if !strings.Contains(runs[0].Version, "workflow-feature") {
		t.Fatalf("run version = %q, want the router-chosen workflow", runs[0].Version)
	}
	act := f.reloadActivity(t, placeholder.ID)
	if act.RunID != runs[0].ID {
		t.Fatalf("placeholder run id = %q, want %q", act.RunID, runs[0].ID)
	}
	// 运行层真实跑完后占位回复必须是终态，而不是永远 pending。
	if err := f.svc.WaitWorkflowRunIdle(ctx, f.rootID, "task-1"); err != nil {
		t.Fatalf("WaitWorkflowRunIdle: %v", err)
	}
	waitForCondition(t, func() bool {
		act, err := NewActivityStore(f.store.db).Get(ctx, placeholder.ID)
		return err == nil && act.Status == ActivityStatusCompleted
	})
}

// session_mode：continue 把新一轮 Run 直接绑到任务最近在用的会话；缺省 new
// 留空，由第一个节点惰性建新会话（2026-11-20 用户决策）。
func TestRouterRouteRunWorkflowSessionMode(t *testing.T) {
	cases := []struct {
		name        string
		args        map[string]any
		wantMain    bool
		description string
	}{
		{
			name:        "continue binds the latest task session",
			args:        map[string]any{"workflow_id": "workflow-feature", "session_mode": "continue"},
			wantMain:    true,
			description: "continue 必须接续任务主会话",
		},
		{
			name:        "default starts a new session",
			args:        map[string]any{"workflow_id": "workflow-feature"},
			wantMain:    false,
			description: "默认 new 不能落在任务主会话里",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRouteFixture(t, RouterModeRoute)
			ctx := context.Background()
			if err := f.svc.SetTaskMainSessionKey(ctx, f.rootID, "task-1", "sess-main"); err != nil {
				t.Fatalf("SetTaskMainSessionKey: %v", err)
			}
			f.agent.calls = []scriptedRouterCall{{tool: "router_run_workflow", args: tc.args}}
			if _, _, err := f.activity.CreateUserActivity(ctx, "task-1", "接着上一轮做", CommentWorkflowChoiceEmpty, nil); err != nil {
				t.Fatalf("CreateUserActivity: %v", err)
			}
			f.waitDecision(t, RouterDecisionApplied)
			runs := f.runs(t)
			if len(runs) != 1 {
				t.Fatalf("runs = %d, want 1", len(runs))
			}
			// new 的会话是第一个节点惰性建的，这里只钉「不接续主会话」这条
			// 用户可见契约；建会话/写回 Run 由 prepare 层的用例覆盖。
			got := runs[0].SessionKey
			if tc.wantMain && got != "sess-main" {
				t.Fatalf("run session = %q, want sess-main (%s)", got, tc.description)
			}
			if !tc.wantMain && got == "sess-main" {
				t.Fatalf("run session = %q, must not reuse the task main session (%s)", got, tc.description)
			}
		})
	}
}

func TestRouterRouteMessageAgentUsesRouterBody(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_message_agent",
		args: map[string]any{"body": "检查登录接口的超时配置", "reason": "直接改代码"},
	}}
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "登录有问题", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	f.waitDecision(t, RouterDecisionApplied)
	select {
	case <-f.direct.done:
	case <-time.After(2 * time.Second):
		t.Fatal("direct executor was not started by message_agent")
	}
	if f.direct.got != "检查登录接口的超时配置" {
		t.Fatalf("direct body = %q, want the router's body", f.direct.got)
	}
	waitForCondition(t, func() bool {
		act, err := NewActivityStore(f.store.db).Get(ctx, placeholder.ID)
		return err == nil && act.Status == ActivityStatusCompleted && act.Body == "agent 直连回复"
	})
	if runs := f.runs(t); len(runs) != 0 {
		t.Fatalf("message_agent must not create a run: %#v", runs)
	}
}

func TestRouterRouteAskUserWaitsForReply(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_ask_user",
		args: map[string]any{"question": "要改哪个登录入口？", "options": []any{"Web", "App"}},
	}}
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "改登录", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	f.waitDecision(t, RouterDecisionApplied)
	act := f.reloadActivity(t, placeholder.ID)
	if act.Status != ActivityStatusWaitingUser || !strings.Contains(act.Body, "要改哪个登录入口") {
		t.Fatalf("ask_user activity = status %q body %q", act.Status, act.Body)
	}
}

func TestRouterRouteSilentHidesPlaceholder(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{{tool: "router_silent", args: map[string]any{"reason": "无需回复"}}}
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "（补充）", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	f.waitDecision(t, RouterDecisionApplied)
	visible, err := NewActivityStore(f.store.db).List(ctx, "task-1")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, act := range visible {
		if act.ID == placeholder.ID {
			t.Fatalf("silent placeholder is still visible: %#v", act)
		}
	}
	all, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	found := false
	for _, act := range all {
		if act.ID == placeholder.ID && act.Hidden {
			found = true
		}
	}
	if !found {
		t.Fatal("silent placeholder must stay as a hidden audit row")
	}
}

func TestRouterRouteAgentFailureFallsBackToLegacy(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.err = errors.New("router cli crashed")
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "修复登录", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	decision := f.waitDecision(t, RouterDecisionFallback)
	if !strings.Contains(decision.Error, "router cli crashed") {
		t.Fatalf("fallback error = %q", decision.Error)
	}
	// 决策状态先落库、回落分发随后执行；等回落真的建出 Run 再断言。
	var runs []*WorkflowRun
	waitForCondition(t, func() bool {
		runs = f.runs(t)
		return len(runs) == 1
	})
	act := f.reloadActivity(t, placeholder.ID)
	if act.RunID != runs[0].ID {
		t.Fatalf("fallback must reuse the placeholder: run id %q want %q", act.RunID, runs[0].ID)
	}
	all, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("activities = %d, want user + one reused placeholder", len(all))
	}
}

// TestRouterRouteEmptyFinalTextFallsBackInsteadOfSilent pins T4 D-2: a model
// turn with no tool call and no visible text is a failed decision, not a
// deliberate silence. Turning it into `silent` hides the user's message behind a
// hidden placeholder, so route mode must fall back to the legacy path instead.
func TestRouterRouteEmptyFinalTextFallsBackInsteadOfSilent(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.final = "   " // 无工具调用、空最终文本
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "帮我看看这个报错", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	decision := f.waitDecision(t, RouterDecisionFallback)
	if !strings.Contains(decision.Error, "no decision") {
		t.Fatalf("fallback error = %q, want an explicit empty-decision failure", decision.Error)
	}
	var runs []*WorkflowRun
	waitForCondition(t, func() bool {
		runs = f.runs(t)
		return len(runs) == 1
	})
	act := f.reloadActivity(t, placeholder.ID)
	if act.RunID != runs[0].ID {
		t.Fatalf("fallback must reuse the placeholder: run id %q want %q", act.RunID, runs[0].ID)
	}
	all, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("activities = %d, want user + one reused placeholder", len(all))
	}
}

func TestRouterRouteInvalidActionsRejectAndFallBack(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_message_agent", args: map[string]any{"body": "直连"}},
		{tool: "router_run_workflow", args: map[string]any{"workflow_id": "workflow-debug"}},
	}
	ctx := context.Background()

	_, _, err := f.activity.CreateUserActivity(ctx, "task-1", "修复登录", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	decision := f.waitDecision(t, RouterDecisionRejected)
	if !strings.Contains(decision.Error, "at most one execution") {
		t.Fatalf("rejected error = %q", decision.Error)
	}
	waitForCondition(t, func() bool { return len(f.runs(t)) == 1 })
	// 用户留言回合走 fallbackRoute：同一条回复由旧路径写，救回再写一遍会出现两次。
	// 判据是触发类而不是留言 ID —— 运行期事件决策同样带 UserActivityID。
	all, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	for _, act := range all {
		if strings.HasPrefix(act.ID, "route-rejected:") {
			t.Fatalf("user-message turn must fall back, not salvage: %#v", act)
		}
	}
}

func TestRouterRouteKeepsExplicitWorkflowChoiceOnLegacyPath(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{{tool: "router_say", args: map[string]any{"body": "不应该出现"}}}
	ctx := context.Background()

	listed, err := f.workflows.ListVersions(ctx)
	if err != nil || len(listed) == 0 {
		t.Fatalf("ListVersions: %v", err)
	}
	explicit := ""
	for _, v := range listed {
		if strings.Contains(v.Version, "workflow-debug") {
			explicit = v.Version
			break
		}
	}
	if explicit == "" {
		t.Fatal("no published workflow-debug version")
	}
	if _, agentAct, err := f.activity.CreateUserActivity(ctx, "task-1", "跑调试流程", CommentWorkflowChoiceSpecified, &explicit); err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	} else if agentAct == nil || agentAct.RunID == "" {
		t.Fatalf("explicit choice did not take the legacy path: %#v", agentAct)
	}
	time.Sleep(100 * time.Millisecond)
	decisions, err := NewRouterStore(f.store.db).ListDecisions(ctx, "task-1", 10, time.Time{})
	if err != nil || len(decisions) != 0 {
		t.Fatalf("explicit choice reached the router: %d decisions err=%v", len(decisions), err)
	}
}

func TestRouterStartupRecoveryFailsInterruptedApply(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	routerStore := NewRouterStore(store.db)
	decision := &RouterDecision{
		ID: "dec-interrupted", TaskID: "task-1", RootID: root.ID, TurnID: "turn-interrupted",
		Status: RouterDecisionApplying,
	}
	if err := routerStore.InsertDecision(ctx, decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, IdleClose: time.Hour})
	router := svc.RouterServiceForRoot(root.ID)
	if router == nil {
		t.Fatal("route mode must create a router lane")
	}
	t.Cleanup(router.Close)
	got, err := routerStore.GetDecision(ctx, decision.ID)
	if err != nil {
		t.Fatalf("GetDecision: %v", err)
	}
	if got.Status != RouterDecisionFailed || !strings.Contains(got.Error, "interrupted") {
		t.Fatalf("interrupted decision = status %q error %q", got.Status, got.Error)
	}
}

func TestRouterClaimAppliedSeqIsCompareAndSwap(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	routerStore := NewRouterStore(store.db)
	if err := routerStore.InsertDecision(ctx, &RouterDecision{
		ID: "dec-cas", TaskID: "task-1", RootID: root.ID, TurnID: "turn-cas",
		Status: RouterDecisionApplying,
	}); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	ok, err := routerStore.ClaimAppliedSeq(ctx, "dec-cas", 0)
	if err != nil || !ok {
		t.Fatalf("first claim = %v err=%v", ok, err)
	}
	ok, err = routerStore.ClaimAppliedSeq(ctx, "dec-cas", 0)
	if err != nil || ok {
		t.Fatalf("second claim of the same seq = %v err=%v, want false", ok, err)
	}
	ok, err = routerStore.ClaimAppliedSeq(ctx, "dec-cas", 1)
	if err != nil || !ok {
		t.Fatalf("claim next seq = %v err=%v", ok, err)
	}
	got, err := routerStore.GetDecision(ctx, "dec-cas")
	if err != nil {
		t.Fatalf("GetDecision: %v", err)
	}
	if got.AppliedSeq != 2 {
		t.Fatalf("applied_seq = %d, want 2", got.AppliedSeq)
	}
}

// 回归：模型把 router_silent 和 router_message_agent 同轮调用时，整轮不能被拒。
//
// 现场（2026-11-26 task_d404e3fb7465e26e，01:34/02:42/03:56 三次）：路由器想
// 「转交给主会话、但不另写一句用户回复」，于是同时调用 message_agent 与 silent。
// 旧规则判定 `silent must be the only action`，整轮 rejected —— 转交被丢，worker
// 根本没收到留言，提问更无从发起。归一后 silent 被丢弃，message_agent 正常落地。
func TestRouterRouteMessageAgentWithSilentStillApplies(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_message_agent", args: map[string]any{"body": "按已选方案继续", "reason": "继续干活"}},
		{tool: "router_silent", args: map[string]any{"reason": "转交后不另写回复"}},
	}
	ctx := context.Background()

	_, _, err := f.activity.CreateUserActivity(ctx, "task-1", "继续", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	decision := f.waitDecision(t, RouterDecisionApplied)
	if got := actionKinds(decision.Actions); len(got) != 1 || got[0] != RouterActionMessageAgent {
		t.Fatalf("applied actions = %v, want only message_agent", got)
	}
	select {
	case <-f.direct.done:
	case <-time.After(2 * time.Second):
		t.Fatal("direct executor was not started: silent swallowed the message_agent round")
	}
	if f.direct.got != "按已选方案继续" {
		t.Fatalf("direct body = %q, want the router's body", f.direct.got)
	}
}

// 回归：router_say + router_silent + router_ask_user 同轮时，提问卡必须落地。
//
// 现场（2026-11-26 task_d404e3fb7465e26e，02:35:36）：路由器想「说结论、问用户、
// 不再补充」，三个工具一起调用，整轮 rejected；路由器下一轮自己都写了「上一轮的
// 提问卡没成功送达」，用户等了 4 分钟才看到问题。归一后只剩 [say, ask_user]。
func TestRouterRouteAskUserWithSilentStillApplies(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_say", args: map[string]any{"body": "两个方案都可行，但风险不同。"}},
		{tool: "router_silent", args: map[string]any{"reason": "提问后不另写回复"}},
		{tool: "router_ask_user", args: map[string]any{"question": "走哪个？", "options": []any{"A", "B"}}},
	}
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "这个怎么选", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	decision := f.waitDecision(t, RouterDecisionApplied)
	want := []RouterActionKind{RouterActionSay, RouterActionAskUser}
	if got := actionKinds(decision.Actions); len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("applied actions = %v, want %v", got, want)
	}
	// say 占走同步占位，提问另起一张等待用户的卡。
	say := f.reloadActivity(t, placeholder.ID)
	if say.Status != ActivityStatusCompleted || !strings.Contains(say.Body, "两个方案都可行") {
		t.Fatalf("say activity = status %q body %q", say.Status, say.Body)
	}
	all, err := NewActivityStore(f.store.db).List(ctx, "task-1")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var question *TaskActivity
	for _, act := range all {
		if act.ID != placeholder.ID && act.Type == ActivityTypeQuestion {
			question = act
		}
	}
	if question == nil {
		t.Fatalf("no question card; activities = %+v", all)
	}
	if question.Status != ActivityStatusWaitingUser || !strings.Contains(question.Body, "走哪个？") {
		t.Fatalf("ask_user activity = status %q body %q", question.Status, question.Body)
	}
}
