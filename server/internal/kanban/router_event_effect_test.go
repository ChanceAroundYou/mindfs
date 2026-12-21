package kanban

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// 运行期汇报的端到端可追溯（R1 T8）。

// eventPromptRouterAgent 记录 Router 回合真正看到的 brief，再按脚本动作执行。
type eventPromptRouterAgent struct {
	*scriptedRouterAgent
	mu      sync.Mutex
	prompts []string
}

func newEventPromptRouterAgent(calls ...scriptedRouterCall) *eventPromptRouterAgent {
	return &eventPromptRouterAgent{scriptedRouterAgent: &scriptedRouterAgent{calls: calls}}
}

func (a *eventPromptRouterAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.mu.Lock()
	a.prompts = append(a.prompts, req.Prompt)
	a.mu.Unlock()
	return a.scriptedRouterAgent.RunRouterTurn(ctx, req)
}

func (a *eventPromptRouterAgent) lastPrompt(t *testing.T) string {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.prompts) == 0 {
		t.Fatal("router turn saw no prompt")
	}
	return a.prompts[len(a.prompts)-1]
}

// 运行期汇报不再落第二份历史（计划 §7.4）：重复应用同一决策的 say 既不留
// 活动行也不产生任务侧副作用，旧 Run 的结果一个字都不能改。
func TestRuntimeReportApplyHasNoSideEffects(t *testing.T) {
	ctx := context.Background()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	user := f.addUserActivity(t, "uact-effect")
	task, err := f.store.GetTask(ctx, "task-1")
	must(t, err, "GetTask")
	activities := NewActivityStore(f.store.db)
	must(t, activities.Insert(ctx, &TaskActivity{
		ID: "old-run-result", TaskID: "task-1", RootID: f.root.ID,
		Type: ActivityTypeAgentReply, Role: RoleAgent, Body: "旧 Run 的结果正文",
		RunID: "run-old", Status: ActivityStatusCompleted, Purpose: "result", ReplyToID: user,
	}), "insert old result activity")
	userAct, err := activities.Get(ctx, user)
	must(t, err, "load user activity")
	decision := &RouterDecision{
		ID: "rdec-effect", TaskID: "task-1", RootID: f.root.ID, UserActivityID: user,
		TriggerKind: RouterTriggerRunSettled, TriggerRef: "run-old", TurnID: "revt-turn:effect",
		Status: RouterDecisionApplying,
	}
	action := RouterAction{Seq: 1, Kind: RouterActionSay, Body: "两个节点都成功了"}
	decision.Actions = []RouterAction{action}

	for i := 0; i < 2; i++ {
		if err := f.activity.applyRouteSay(ctx, decision, task, userAct, &routeApplyState{}, action); err != nil {
			t.Fatalf("applyRouteSay run %d: %v", i+1, err)
		}
	}

	visible, err := activities.List(ctx, "task-1")
	must(t, err, "List activities")
	for _, act := range visible {
		if act.RouterDecisionID == decision.ID {
			t.Fatalf("runtime report wrote activity row %s (body=%q), want none: %#v", act.ID, act.Body, act)
		}
	}
	task, err = f.store.GetTask(ctx, "task-1")
	must(t, err, "reload task")
	if task.ResultSummary != "" {
		t.Fatalf("result_summary = %q, want empty（运行期进度汇报不写卡片）", task.ResultSummary)
	}
	old, err := activities.Get(ctx, "old-run-result")
	must(t, err, "reload old result")
	if old.Body != "旧 Run 的结果正文" || old.Status != ActivityStatusCompleted ||
		old.RunID != "run-old" || old.RouterDecisionID != "" {
		t.Fatalf("old run result activity was rewritten: %#v", old)
	}
}

// 心跳进度只是转录里的一段话：不落历史、不碰卡片，先前那条进度也纹丝不动。
func TestHeartbeatProgressWritesNoHistory(t *testing.T) {
	ctx := context.Background()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	user := f.addUserActivity(t, "uact-heartbeat-visible")
	task, err := f.store.GetTask(ctx, "task-1")
	must(t, err, "GetTask")
	activities := NewActivityStore(f.store.db)
	must(t, activities.Insert(ctx, &TaskActivity{
		ID: "prior-progress", TaskID: "task-1", RootID: f.root.ID,
		Type: ActivityTypeAgentReply, Role: RoleAgent, Body: "仍在运行",
		Status: ActivityStatusCompleted, Purpose: "progress", ReplyToID: user,
	}), "insert prior progress")
	userAct, err := activities.Get(ctx, user)
	must(t, err, "load user activity")
	decision := &RouterDecision{
		ID: "rdec-heartbeat-visible", TaskID: "task-1", RootID: f.root.ID,
		UserActivityID: user, TriggerKind: RouterTriggerTurnHeartbeat,
		TurnID: "revt-turn:heartbeat-visible", Status: RouterDecisionApplying,
	}
	action := RouterAction{Seq: 1, Kind: RouterActionSay, Purpose: "progress", Body: "仍在运行"}
	must(t, f.activity.applyRouteSay(ctx, decision, task, userAct, &routeApplyState{}, action), "apply heartbeat progress")

	got, err := activities.Get(ctx, "prior-progress")
	must(t, err, "reload prior progress")
	if got.Body != "仍在运行" || got.Status != ActivityStatusCompleted || got.Hidden {
		t.Fatalf("prior progress was rewritten: %#v", got)
	}
	visible, err := activities.List(ctx, "task-1")
	must(t, err, "List activities")
	if len(visible) != 2 {
		t.Fatalf("heartbeat progress added history rows: %#v", visible)
	}
	task, err = f.store.GetTask(ctx, "task-1")
	must(t, err, "reload task")
	if task.ResultSummary != "" {
		t.Fatalf("result_summary = %q, want empty（心跳进度不写卡片）", task.ResultSummary)
	}
}

// 行为 7：运行期 silent 必须把理由落库可读，事件 done，且不新增可见活动；它的
// 判断依据是事件 brief 里的证据，不是另一份世界摘要。
func TestRuntimeSilentReason(t *testing.T) {
	ctx := context.Background()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	const reason = "启动对账没有变化，无需打扰用户"
	agent := newEventPromptRouterAgent(scriptedRouterCall{tool: "router_stay_silent", args: map[string]any{"reason": reason}})
	f.svc.SetRouterAgent(agent)
	f.addRun(t, "task-1", "run-silent", WorkflowTriggeredByUser, map[string]string{"agent-1": RunflowNodeSuccess})
	f.addRunflowNode(t, RunflowNode{ID: "nr-silent", RunID: "run-silent", NodeID: "agent-1",
		Status: RunflowNodeSuccess, Output: map[string]any{"summary": "启动对账完成"}})
	f.setTaskStatus(t, "task-1", StatusSuccess)
	user := f.addUserActivity(t, "uact-silent")
	ev := f.addEvent(t, RouterEvent{
		Kind: RouterEventRunSettled, TurnID: "silent-turn", UserActivityID: user, RunID: "run-silent",
		PayloadJSON: `{"run_id":"run-silent","status":"success"}`,
	})
	if _, err := f.router.ConsumeRouterEvents(ctx, time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventDone)

	prompt := agent.lastPrompt(t)
	if !strings.Contains(prompt, ev.ID) {
		t.Fatalf("router prompt does not carry the event id %q:\n%s", ev.ID, prompt)
	}
	if !strings.Contains(prompt, "启动对账完成") {
		t.Fatalf("router prompt does not carry the node output summary:\n%s", prompt)
	}
	decision, err := NewRouterStore(f.store.db).DecisionByTurn(ctx, "task-1", ev.TurnID)
	must(t, err, "DecisionByTurn")
	if len(decision.Actions) != 1 || decision.Actions[0].Kind != RouterActionSilent {
		t.Fatalf("decision actions = %#v, want a single silent", decision.Actions)
	}
	if decision.Actions[0].Reason != reason {
		t.Fatalf("silent reason = %q, want %q", decision.Actions[0].Reason, reason)
	}
	visible, err := NewActivityStore(f.store.db).List(ctx, "task-1")
	must(t, err, "List activities")
	if len(visible) != 1 || visible[0].ID != user {
		t.Fatalf("silent added visible activities: %#v", visible)
	}
}

// 行为 8b：模型只说话、没调写入工具时，合成出来的 say 在事件回合里也必须是
// progress。`synthesizeActions` 是用户对话的默认 chat，事件回合要改写成汇报。
func TestRuntimeEventSynthesizedSayIsProgress(t *testing.T) {
	ctx := context.Background()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	const body = "两个节点都成功了，没有别的要说的"
	agent := &scriptedRouterAgent{final: body}
	f.svc.SetRouterAgent(agent)
	f.addRun(t, "task-1", "run-synth", WorkflowTriggeredByUser, map[string]string{"agent-1": RunflowNodeSuccess})
	f.addRunflowNode(t, RunflowNode{ID: "nr-synth", RunID: "run-synth", NodeID: "agent-1",
		Status: RunflowNodeSuccess, Output: map[string]any{"summary": "完成"}})
	f.setTaskStatus(t, "task-1", StatusSuccess)
	user := f.addUserActivity(t, "uact-synth")
	ev := f.addEvent(t, RouterEvent{
		Kind: RouterEventRunSettled, TurnID: "synth-turn", UserActivityID: user, RunID: "run-synth",
		PayloadJSON: `{"run_id":"run-synth","status":"success"}`,
	})
	if _, err := f.router.ConsumeRouterEvents(ctx, time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventDone)

	decision, err := NewRouterStore(f.store.db).DecisionByTurn(ctx, "task-1", ev.TurnID)
	must(t, err, "DecisionByTurn")
	if len(decision.Actions) != 1 || decision.Actions[0].Kind != RouterActionSay || decision.Actions[0].Body != body {
		t.Fatalf("decision actions = %#v, want one synthesized say", decision.Actions)
	}
	if decision.Actions[0].Purpose != "progress" {
		t.Fatalf("synthesized say purpose = %q, want progress for runtime events", decision.Actions[0].Purpose)
	}
	assertNoDecisionReplyRows(t, f.store, "task-1", decision.ID)
}

// 行为 7：运行期汇报的真值是决策动作与会话转录：决策 applied、动作带正文、
// 不落活动行，且事件 brief 的证据出现在 prompt 里。
func TestRuntimeEventPromptTraceability(t *testing.T) {
	ctx := context.Background()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	const body = "两个节点都完成了：登录页已改好"
	agent := newEventPromptRouterAgent(scriptedRouterCall{tool: "router_message_user", args: map[string]any{"body": body}})
	f.svc.SetRouterAgent(agent)
	f.addRun(t, "task-1", "run-trace", WorkflowTriggeredByUser, map[string]string{
		"agent-1": RunflowNodeSuccess, "agent-2": RunflowNodeSuccess,
	})
	f.addRunflowNode(t, RunflowNode{ID: "nr-trace-1", RunID: "run-trace", NodeID: "agent-1",
		Status: RunflowNodeSuccess, Output: map[string]any{"summary": "登录页已改好"}})
	f.addRunflowNode(t, RunflowNode{ID: "nr-trace-2", RunID: "run-trace", NodeID: "agent-2",
		Status: RunflowNodeSuccess, Output: map[string]any{"summary": "补了三条测试"}})
	f.setTaskStatus(t, "task-1", StatusSuccess)
	user := f.addUserActivity(t, "uact-trace")
	ev := f.addEvent(t, RouterEvent{
		Kind: RouterEventRunSettled, TurnID: "trace-turn", UserActivityID: user, RunID: "run-trace",
		PayloadJSON: `{"run_id":"run-trace","status":"success"}`,
	})
	if _, err := f.router.ConsumeRouterEvents(ctx, time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventDone)

	prompt := agent.lastPrompt(t)
	for _, want := range []string{ev.ID, "登录页已改好", "补了三条测试"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("router prompt is missing %q:\n%s", want, prompt)
		}
	}
	decision, err := NewRouterStore(f.store.db).DecisionByTurn(ctx, "task-1", ev.TurnID)
	must(t, err, "DecisionByTurn")
	if decision.Status != RouterDecisionApplied {
		t.Fatalf("decision status = %q (%s), want applied", decision.Status, decision.Error)
	}
	if len(decision.Actions) != 1 || decision.Actions[0].Kind != RouterActionSay || decision.Actions[0].Body != body {
		t.Fatalf("decision actions = %#v, want one say carrying the reply body", decision.Actions)
	}
	// 模型没写 purpose 时，运行期 say 的默认必须是 progress（用户留言仍是 chat）。
	// 只能在工具默认值层做：apply 层看到的已经是工具填好的值。
	if decision.Actions[0].Purpose != "progress" {
		t.Fatalf("final say purpose = %q, want progress for runtime events", decision.Actions[0].Purpose)
	}
	visible, err := NewActivityStore(f.store.db).List(ctx, "task-1")
	must(t, err, "List activities")
	if len(visible) != 1 || visible[0].ID != user {
		t.Fatalf("runtime report added history rows: %#v", visible)
	}
}
