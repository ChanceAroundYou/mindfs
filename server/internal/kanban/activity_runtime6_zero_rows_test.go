package kanban

import (
	"context"
	"testing"
	"time"
)

// 运行时六零活动行回归（G-WTQ：退役启动占位 / 在飞 AgentReply 活动子系统）。
//
// 新运行时的启动链全程只写结构化真值：启动账本（router_launch_effects，登记时
// 就带确定性 Run ID）、Runflow/RunflowNode 行、决策行与事件。task_activities
// 零行。崩溃恢复依赖同一份证据：登记后未启动的意图可重试；Run 已建而未 Mark 的
// 现场按确定性 Run 跳过重放；孤儿收口只作用在遗留回复行上。
//
// 遗留兼容（有门）：带 PlaceholderActivityID 的旧触发路径仍读占位行；完成判定
// 在无节点证据时回退 LiveReplyExists，只服务还留着「用户留言即活动行」旧形状的卡。

// runtime6UserAnchor 构造与新运行时一致的内存用户留言锚点：没有活动行，只有 ID
// 参与启动归属（真实留言的持久真值在 message_queue 与决策载荷里）。
func runtime6UserAnchor(taskID, rootID, id string) *TaskActivity {
	return &TaskActivity{
		ID: id, TaskID: taskID, RootID: rootID,
		Type: ActivityTypeUserMessage, Author: "user", Role: RoleUser,
		Status: ActivityStatusCompleted, Body: "source",
	}
}

func runtime6AssertNoActivityRows(t *testing.T, store *TaskStore, taskID string) {
	t.Helper()
	rows, err := NewActivityStore(store.db).ListIncludingHidden(context.Background(), taskID)
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("task_activities rows = %+v, want 0 for the new runtime", rows)
	}
}

// TestRuntime6LaunchDispatchLeavesNoActivityRows 钉住启动 → 交付全链路：零活动行，
// 启动证据是确定性 Run + 已启动账本，正文落到节点 prompt，执行器恰好跑一次。
func TestRuntime6LaunchDispatchLeavesNoActivityRows(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	userAct := runtime6UserAnchor("task-1", f.rootID, "act-r6-user")
	decision := &RouterDecision{
		ID: "decision-r6-launch", TaskID: "task-1", RootID: f.rootID,
		UserActivityID: userAct.ID,
		TriggerKind:    RouterTriggerUserMessage, TurnID: "turn-r6-launch",
		Status:  RouterDecisionApplying,
		Actions: []RouterAction{{Seq: 0, Kind: RouterActionMessageAgent, Body: "perform work"}},
	}
	if err := f.activity.applyRouteMessageAgent(ctx, decision, task, userAct, &routeApplyState{}, decision.Actions[0]); err != nil {
		t.Fatalf("applyRouteMessageAgent: %v", err)
	}
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatalf("WaitActivityTurnsIdle: %v", err)
	}
	runs := f.runs(t)
	if len(runs) != 1 || runs[0].ID != routeLaunchRunID(decision.ID, 0) {
		t.Fatalf("runs = %d, want the single deterministic run %q", len(runs), routeLaunchRunID(decision.ID, 0))
	}
	if got := runs[0].Graph.Nodes[0].Params["prompt"]; got != "perform work" {
		t.Fatalf("node prompt = %v, want the router's body", got)
	}
	effect, err := NewRouterStore(f.store.db).RouteLaunchEffect(ctx, decision.ID, 0)
	if err != nil {
		t.Fatalf("RouteLaunchEffect: %v", err)
	}
	if !effect.Started || effect.RunID != runs[0].ID {
		t.Fatalf("effect = %+v, want started and bound to the run", effect)
	}
	runtime6AssertNoActivityRows(t, f.store, "task-1")
}

// TestRuntime6DuplicateLaunchAppliesOnce 钉住重复启动幂等：同一决策再交付一次，
// 账本已 started → 不再起第二个 Run、不再调执行器，仍然零活动行。
func TestRuntime6DuplicateLaunchAppliesOnce(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	userAct := runtime6UserAnchor("task-1", f.rootID, "act-r6-dup")
	decision := &RouterDecision{
		ID: "decision-r6-dup", TaskID: "task-1", RootID: f.rootID,
		UserActivityID: userAct.ID,
		TriggerKind:    RouterTriggerUserMessage, TurnID: "turn-r6-dup",
		Status:  RouterDecisionApplying,
		Actions: []RouterAction{{Seq: 0, Kind: RouterActionMessageAgent, Body: "perform work"}},
	}
	for i := 0; i < 2; i++ {
		if err := f.activity.applyRouteMessageAgent(ctx, decision, task, userAct, &routeApplyState{}, decision.Actions[0]); err != nil {
			t.Fatalf("apply %d: %v", i, err)
		}
	}
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatalf("WaitActivityTurnsIdle: %v", err)
	}
	if got := len(f.runs(t)); got != 1 {
		t.Fatalf("runs = %d, want exactly one after duplicate launch", got)
	}
	runtime6AssertNoActivityRows(t, f.store, "task-1")
}

// TestRuntime6LaunchCrashBetweenRegisterAndLaunchRetries 钉住「登记后、启动前崩溃」：
// 账本带着确定性 Run ID 但尚未交付，重放照常启动并 Mark，恢复保证不降。
func TestRuntime6LaunchCrashBetweenRegisterAndLaunchRetries(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	userAct := runtime6UserAnchor("task-1", f.rootID, "act-r6-crash")
	decision := &RouterDecision{
		ID: "decision-r6-crash", TaskID: "task-1", RootID: f.rootID,
		UserActivityID: userAct.ID,
		TriggerKind:    RouterTriggerUserMessage, TurnID: "turn-r6-crash",
		Status:  RouterDecisionApplying,
		Actions: []RouterAction{{Seq: 0, Kind: RouterActionMessageAgent, Body: "perform work"}},
	}
	store := NewRouterStore(f.store.db)
	// 崩溃现场：账本已登记确定性 Run ID，进程死在交给执行器之前。
	if _, err := store.BeginRouteLaunchWithRun(ctx, decision.ID, string(RouterActionMessageAgent), 0, routeLaunchRunID(decision.ID, 0)); err != nil {
		t.Fatalf("BeginRouteLaunchWithRun: %v", err)
	}
	if err := f.activity.applyRouteMessageAgent(ctx, decision, task, userAct, &routeApplyState{}, decision.Actions[0]); err != nil {
		t.Fatalf("retry apply: %v", err)
	}
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatalf("WaitActivityTurnsIdle: %v", err)
	}
	runs := f.runs(t)
	if len(runs) != 1 || runs[0].ID != routeLaunchRunID(decision.ID, 0) {
		t.Fatalf("runs = %d, want the deterministic run after retry", len(runs))
	}
	effect, err := store.RouteLaunchEffect(ctx, decision.ID, 0)
	if err != nil {
		t.Fatalf("RouteLaunchEffect: %v", err)
	}
	if !effect.Started || effect.RunID != runs[0].ID {
		t.Fatalf("effect = %+v, want started and bound to the run after retry", effect)
	}
	runtime6AssertNoActivityRows(t, f.store, "task-1")
}

// TestRuntime6LaunchCrashAfterRunCreatedSkipsReplay 钉住「Run 已建、Mark 前崩溃」：
// 确定性 Run 行就是启动证据，重放跳过、不再执行，也不留活动行。
func TestRuntime6LaunchCrashAfterRunCreatedSkipsReplay(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	decision := &RouterDecision{
		ID: "decision-r6-runfirst", TaskID: "task-1", RootID: f.rootID,
		TriggerKind: RouterTriggerUserMessage, TurnID: "turn-r6-runfirst",
		Status:  RouterDecisionApplying,
		Actions: []RouterAction{{Seq: 0, Kind: RouterActionMessageAgent, Body: "perform work"}},
	}
	runID := routeLaunchRunID(decision.ID, 0)
	store := NewRouterStore(f.store.db)
	if _, err := store.BeginRouteLaunchWithRun(ctx, decision.ID, string(RouterActionMessageAgent), 0, runID); err != nil {
		t.Fatalf("BeginRouteLaunchWithRun: %v", err)
	}
	// 崩溃现场：Run 行已落库，进程死在 Mark started 之前。
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := f.store.db.ExecContext(ctx, `
INSERT INTO runflows (id, task_id, graph_json, created_at, updated_at)
VALUES (?, ?, '{}', ?, ?)`, runID, "task-1", stamp, stamp); err != nil {
		t.Fatalf("insert run: %v", err)
	}
	dispatched, err := f.activity.routeLaunchStructuredDispatched(ctx, decision, decision.Actions[0])
	if err != nil || !dispatched {
		t.Fatalf("dispatched = %v, err = %v, want the run row as dispatch evidence", dispatched, err)
	}
	called := false
	if err := f.activity.dispatchRouteLaunchStructured(ctx, decision, decision.Actions[0], func(string) error {
		called = true
		return nil
	}); err != nil {
		t.Fatalf("replay dispatch: %v", err)
	}
	if called {
		t.Fatal("replay must not launch again when the deterministic run already exists")
	}
	if got := len(f.runs(t)); got != 1 {
		t.Fatalf("runs = %d, want 1 (no duplicate launch on replay)", got)
	}
	runtime6AssertNoActivityRows(t, f.store, "task-1")
}

func runtime6CompletionItem(t *testing.T, report CompletionReport, id string) CompletionItemStatus {
	t.Helper()
	for _, item := range report.Items {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("completion report missing item %q: %+v", id, report.Items)
	return CompletionItemStatus{}
}

// TestRuntime6DirectCompletionReadsNodes 钉住直连完成判定在新运行时的证据来源：
// 没有活动行也三条机检全过；有 running 节点时 no_live_reply 按节点行拦下。
func TestRuntime6DirectCompletionReadsNodes(t *testing.T) {
	ctx := context.Background()
	f := newTaskHealthFixture(t, "task-r6-direct", StatusRunning, "sess-r6")
	task, err := f.store.GetTask(ctx, "task-r6-direct")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	report, err := evaluateDirectCompletion(ctx, f.store, task)
	if err != nil {
		t.Fatalf("evaluateDirectCompletion: %v", err)
	}
	if !report.Passed {
		t.Fatalf("report = %+v, want passed for a clean new-runtime task", report)
	}
	if item := runtime6CompletionItem(t, report, "reply_settled"); !item.Pass {
		t.Fatalf("reply_settled = %+v, want N/A pass without legacy rows", item)
	}
	if item := runtime6CompletionItem(t, report, "no_live_reply"); !item.Pass {
		t.Fatalf("no_live_reply = %+v, want pass without live evidence", item)
	}
	runtime6AssertNoActivityRows(t, f.store, "task-r6-direct")

	// 存活真值是节点行：running 节点让 no_live_reply 拦下，全程仍零活动行。
	f.insertRunningNode(t, "run-r6-live", "node-r6-live", "sess-r6", time.Now())
	report, err = evaluateDirectCompletion(ctx, f.store, task)
	if err != nil {
		t.Fatalf("evaluateDirectCompletion with node: %v", err)
	}
	if item := runtime6CompletionItem(t, report, "no_live_reply"); item.Pass {
		t.Fatalf("no_live_reply = %+v, want blocked by the running node", item)
	}
	runtime6AssertNoActivityRows(t, f.store, "task-r6-direct")
}

// TestRuntime6LegacyReplyRowsStillGateCompletion 钉住遗留兼容门：旧形状的卡
// （用户留言 + 在飞回复行）仍按行判定，no_live_reply 回退 LiveReplyExists。
func TestRuntime6LegacyReplyRowsStillGateCompletion(t *testing.T) {
	ctx := context.Background()
	f := newOrphanReplyFixture(t, "task-1", "sess-r6-legacy")
	f.addUserMessage(t)
	f.addReply(t, "act-r6-legacy-reply", "", ActivityStatusPending)
	task := f.task(t)
	report, err := evaluateDirectCompletion(ctx, f.store, task)
	if err != nil {
		t.Fatalf("evaluateDirectCompletion: %v", err)
	}
	if report.Passed {
		t.Fatalf("report = %+v, want blocked while the legacy reply is in flight", report)
	}
	if item := runtime6CompletionItem(t, report, "reply_settled"); item.Pass {
		t.Fatalf("reply_settled = %+v, want the legacy row judged by row", item)
	}
	live := runtime6CompletionItem(t, report, "no_live_reply")
	if live.Pass {
		t.Fatalf("no_live_reply = %+v, want the legacy pending reply to keep the task busy", live)
	}
	rows, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("legacy rows = %d, want the 2 fixture rows untouched (compat is read-only)", len(rows))
	}
}

// TestRuntime6StartupOrphanSweepLeavesStructuredLaunchAlone 钉住启动收口：新运行时
// 没有遗留回复行可结算，孤儿扫描是 no-op；登记的未启动意图原样保留给重放。
func TestRuntime6StartupOrphanSweepLeavesStructuredLaunchAlone(t *testing.T) {
	ctx := context.Background()
	f := newTaskHealthFixture(t, "task-r6-orphan", StatusRunning, "sess-r6-orphan")
	decisionID := "decision-r6-orphan"
	runID := routeLaunchRunID(decisionID, 0)
	store := NewRouterStore(f.store.db)
	if _, err := store.BeginRouteLaunchWithRun(ctx, decisionID, string(RouterActionMessageAgent), 0, runID); err != nil {
		t.Fatalf("BeginRouteLaunchWithRun: %v", err)
	}
	f.svc.settleOrphanDirectReplies(ctx, f.store)
	runtime6AssertNoActivityRows(t, f.store, "task-r6-orphan")
	effect, err := store.RouteLaunchEffect(ctx, decisionID, 0)
	if err != nil {
		t.Fatalf("RouteLaunchEffect: %v", err)
	}
	if effect.Started || effect.RunID != runID {
		t.Fatalf("effect = %+v, want the pending intent untouched by the sweep", effect)
	}
	task, err := f.store.GetTask(ctx, "task-r6-orphan")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusRunning {
		t.Fatalf("task status = %q, want running (nothing was settled)", task.Status)
	}
}

// TestRuntime6HealthSweepOnNodeEvidenceLeavesNoActivityRows 钉住巡检在新运行时的
// 证据来源：running 节点 + 会话水位产出 turn_stalled，全程零活动行。
func TestRuntime6HealthSweepOnNodeEvidenceLeavesNoActivityRows(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f := newTaskHealthFixture(t, "task-r6-health", StatusRunning, "sess-r6-health")
	f.insertRunningNode(t, "run-r6-health", "node-r6-health", "sess-r6-health", now.Add(-30*time.Minute))
	f.svc.NoteSessionTurnOutput(ctx, f.rootID, "sess-r6-health", now.Add(-12*time.Minute))
	if _, err := f.svc.taskHealthSweep(ctx, f.rootID, now); err != nil {
		t.Fatalf("taskHealthSweep: %v", err)
	}
	events := f.events(t)
	if len(events) != 1 || events[0].Kind != RouterEventTurnStalled {
		t.Fatalf("events = %+v, want one turn_stalled from node evidence", events)
	}
	runtime6AssertNoActivityRows(t, f.store, "task-r6-health")
}
