package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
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
	// 每次回合实际透传给 Router 的 Agent/Model/Effort，用于验证按轮 override。
	agents  []string
	models  []string
	efforts []string
	// sessionKeys 非空时按回合返回不同的会话键（用于验证修复回合换了会话后的回写）。
	sessionKeys []string
	// prompts 记录每轮实际下发的 brief JSON，用于断言 payload 里有什么/没有什么。
	prompts []string
	// beforeCall 非 nil 时在每次工具调用前回调，用于在回合中途注入外部状态变化
	// （如任务完成）；nil 时行为与既有用例一致。
	beforeCall func(callIndex int)
	// resolveCall 非 nil 时在每次工具调用前改写参数（用真实库里的 Ask ID 等动态值）。
	resolveCall func(turn, callIndex int, args map[string]any) map[string]any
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
	turnIndex := a.turn
	a.turn++
	err := a.err
	final := a.final
	a.sessions = append(a.sessions, req.SessionKey)
	a.agents = append(a.agents, req.Agent)
	a.models = append(a.models, req.Model)
	a.efforts = append(a.efforts, req.Effort)
	a.prompts = append(a.prompts, req.Prompt)
	a.mu.Unlock()
	if err != nil {
		return RouterAgentResult{}, err
	}
	for i, call := range calls {
		if a.beforeCall != nil {
			a.beforeCall(i)
		}
		var spec *RouterToolSpec
		for j := range req.Tools {
			if req.Tools[j].Name == call.tool {
				spec = &req.Tools[j]
				break
			}
		}
		if spec == nil {
			return RouterAgentResult{}, errors.New("tool not exposed: " + call.tool)
		}
		args := call.args
		if a.resolveCall != nil {
			args = a.resolveCall(turnIndex, i, args)
		}
		raw, err := json.Marshal(args)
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

func (a *scriptedRouterAgent) lastTurnConfig() (agent, model, effort string, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(a.agents)
	if n == 0 {
		return "", "", "", false
	}
	return a.agents[n-1], a.models[n-1], a.efforts[n-1], true
}

func (a *scriptedRouterAgent) lastPrompt() (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(a.prompts)
	if n == 0 {
		return "", false
	}
	return a.prompts[n-1], true
}

type routeFixture struct {
	svc        *Service
	rootID     string
	store      *TaskStore
	activity   *ActivityService
	workflows  *WorkflowStore
	agent      *scriptedRouterAgent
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
		node.Params["model"] = "sonnet"
		if _, err := workflows.CreateDraft(ctx, id, "", "tester", wfDef(node)); err != nil {
			t.Fatalf("CreateDraft(%s): %v", id, err)
		}
		if _, err := workflows.PublishDraft(ctx, id, "r1", "tester"); err != nil {
			t.Fatalf("PublishDraft(%s): %v", id, err)
		}
		// 生产装配会带上作者元数据；不带标签的 workflow 永远进不了推荐候选，
		// 旧路径回落就会被误判成「没有可自动选择的库」而直连。
		if err := workflows.UpdateMeta(ctx, id, &WorkflowMeta{
			Name:              id + " 名称",
			Description:       "测试用 workflow",
			AutoSelectEnabled: true,
		}); err != nil {
			t.Fatalf("UpdateMeta(%s): %v", id, err)
		}
	}
	svc.Workflows = workflows
	// 另存/固化的审批待办必须有归属用户；测试用固定 id。
	svc.SetApprovalUserProvider(func() string { return publishTestUser })
	svc.SetWorkflowLLM(fakeWorkflowLLM{response: `{"workflow_id":"workflow-debug","reason":"测试","match_score":0.8}`})
	agent := &scriptedRouterAgent{}
	nodeRunner := &scriptedWorkflowNodeRunner{outcomes: []WorkflowNodeResult{{Outcome: WorkflowNodeDone}}}
	svc.SetRouterConfig(RouterConfig{Mode: mode, IdleClose: time.Hour})
	svc.SetRouterAgent(agent)
	svc.SetWorkflowNodeRunner(nodeRunner)
	router := svc.RouterServiceForRoot(root.ID)
	if router != nil {
		router.legacyModelForTest = true
	}
	t.Cleanup(router.Close)
	// Close 只停坐标循环，不排空 lane；lane 里的回合仍会写任务库，必须在 TempDir
	// 清理前有界等它收尾，否则 RemoveAll 与建库目录竞争，偶发「directory not empty」。
	t.Cleanup(func() { waitRouterLaneIdle(t, router, "task-1", false) })
	activity, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	return &routeFixture{svc: svc, rootID: root.ID, store: store, activity: activity, workflows: workflows, agent: agent, nodeRunner: nodeRunner, router: router}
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

func (f *routeFixture) runs(t *testing.T) []*Runflow {
	t.Helper()
	runs, err := f.store.ListRunflowsForTask(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("ListRunflowsForTask: %v", err)
	}
	return runs
}

func TestRuntimeRouteMessageAgentReplayStartsOnlyOnce(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	userAct, _, err := f.activity.CreateUserActivity(ctx, "task-1", "source", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatal(err)
	}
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
		// 真实运行期路径没有 placeholder；启动证据由确定性 Run 与启动账本承载。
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
	runs := f.runs(t)
	if len(runs) != 1 || runs[0].WorkflowID != WorkflowBuiltInID {
		t.Fatalf("built-in runflow after launch = %d runs, want exactly one", len(runs))
	}
	if got := runs[0].Graph.Nodes[0].Params["prompt"]; got != "perform work" {
		t.Fatalf("node prompt = %v, want the router's body", got)
	}
	if runs[0].ID != routeLaunchRunID(decision.ID, 0) {
		t.Fatalf("run id = %q, want deterministic %q", runs[0].ID, routeLaunchRunID(decision.ID, 0))
	}
	// 外部启动已发生、applied_seq 尚未推进时的重放。
	if _, err := f.store.db.ExecContext(ctx, `UPDATE router_decisions SET status=?,applied_seq=0 WHERE id=?`, RouterDecisionApplying, decision.ID); err != nil {
		t.Fatal(err)
	}
	apply()
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if runs := f.runs(t); len(runs) != 1 {
		t.Fatalf("built-in runflows after replay = %d, want exactly one", len(runs))
	}
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatal(err)
	}
	effect, err := store.RouteLaunchEffect(ctx, decision.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !effect.Started || effect.Kind != string(RouterActionMessageAgent) || effect.RunID != runs[0].ID {
		t.Fatalf("launch effect = %+v, want started message_agent bound to run %q", effect, runs[0].ID)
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
	if err := f.svc.WaitRunflowIdle(ctx, f.rootID, "task-1"); err != nil {
		t.Fatal(err)
	}
	if runs := f.runs(t); len(runs) != 1 {
		t.Fatalf("workflow runs = %d, want exactly one", len(runs))
	} else if runs[0].ID != routeLaunchRunID(decision.ID, 0) {
		t.Fatalf("run id = %q, want deterministic %q", runs[0].ID, routeLaunchRunID(decision.ID, 0))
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
	if err := f.svc.WaitRunflowIdle(ctx, f.rootID, "task-1"); err != nil {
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
	if !effect.Started || effect.Kind != string(RouterActionRunWorkflow) || effect.RunID != routeLaunchRunID(decision.ID, 0) {
		t.Fatalf("launch effect = %+v, want started run_workflow bound to deterministic run %q", effect, routeLaunchRunID(decision.ID, 0))
	}
}

// started 只是「启动已交给执行器」，不能顶替 Run/会话的完成判定，也不能回写
// 决策状态或 applied_seq；pending 记录在副作用真正启动前被崩溃打断时可重试。
