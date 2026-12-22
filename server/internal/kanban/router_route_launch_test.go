package kanban

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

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
	effectID := routeLaunchEffectActivityID(decision, action)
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

// TestRouterRunWorkflowPreRunFailureLeavesRetryableIntent 钉住启动前失败的补偿：
// 版本解析失败时结构化路径不留任何占位回复行（新运行时 task_activities 零行），
// 账本记下确定性 Run ID 的未启动意图，重放可以重试。
func TestRouterRunWorkflowPreRunFailureLeavesRetryableIntent(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	// 新运行时的用户留言锚点没有活动行（真值在 message_queue/决策载荷）。
	userAct := &TaskActivity{
		ID: "act-prerun-user", TaskID: "task-1", RootID: f.rootID,
		Type: ActivityTypeUserMessage, Role: RoleUser, Body: "source",
	}
	decision := &RouterDecision{
		ID: "decision-workflow-prerun", TaskID: "task-1", RootID: f.rootID,
		UserActivityID: userAct.ID,
		TriggerKind:    RouterTriggerRunSettled, TriggerRef: "run-source", TurnID: "turn-workflow-prerun",
		Status:  RouterDecisionApplying,
		Actions: []RouterAction{{Seq: 0, Kind: RouterActionRunWorkflow, WorkflowID: "workflow-missing", Body: "run it"}},
	}
	action := decision.Actions[0]
	if err := f.activity.applyRouteRunWorkflow(ctx, decision, task, userAct, &routeApplyState{}, action); err == nil {
		t.Fatal("pre-run version failure should surface as an error")
	}
	rows, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("task_activities rows = %+v, want 0 after pre-run failure", rows)
	}
	effect, err := NewRouterStore(f.store.db).RouteLaunchEffect(ctx, decision.ID, action.Seq)
	if err != nil {
		t.Fatalf("RouteLaunchEffect: %v", err)
	}
	if effect.Started {
		t.Fatalf("effect = %+v, want pending intent (not started)", effect)
	}
	if effect.RunID != routeLaunchRunID(decision.ID, action.Seq) {
		t.Fatalf("effect.RunID = %q, want deterministic run id %q", effect.RunID, routeLaunchRunID(decision.ID, action.Seq))
	}
	// Run 没建出来、账本也没 Mark：不算启动证据，重放仍可重试。
	dispatched, err := f.activity.routeLaunchStructuredDispatched(ctx, decision, action)
	if err != nil {
		t.Fatalf("routeLaunchStructuredDispatched: %v", err)
	}
	if dispatched {
		t.Fatal("pre-run failure must not count as dispatch evidence")
	}
}

func TestRuntimeRoutePendingAgentLaunchRecoversByEvidence(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	userAct, _, err := f.activity.CreateUserActivity(ctx, "task-1", "source", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatal(err)
	}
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
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatal(err)
	}
	runs := f.runs(t)
	if len(runs) != 1 || runs[0].WorkflowID != WorkflowBuiltInID {
		t.Fatalf("pending replay must land one built-in runflow, got %d runs", len(runs))
	}
	if got := runs[0].Graph.Nodes[0].Params["prompt"]; got != "perform work" {
		t.Fatalf("node prompt = %v, want the router's body", got)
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
	if runs := f.runs(t); len(runs) != 1 {
		t.Fatalf("started-less replay must not launch again, got %d runs", len(runs))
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
	if err := f.svc.WaitRunflowIdle(ctx, f.rootID, "task-1"); err != nil {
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
	if err := f.svc.WaitRunflowIdle(ctx, f.rootID, "task-1"); err != nil {
		t.Fatal(err)
	}
	if runs := f.runs(t); len(runs) != 1 {
		t.Fatalf("workflow runs after started-less replay = %d, want one", len(runs))
	}
	if f.nodeRunner.runCalls != 1 {
		t.Fatalf("workflow executor after started-less replay = %d, want one", f.nodeRunner.runCalls)
	}
}
