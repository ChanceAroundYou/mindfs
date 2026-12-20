package api

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

// fakeWorkflowOutputLLM stands in for the Router's one-shot model during the
// result-normalization step. It records prompts so tests can prove the worker
// never sees the JSON envelope contract.
type fakeWorkflowOutputLLM struct {
	prompts  []string
	response string
	// responses 逐次消费；用完后回落到 response。修复轮用例靠它排「先坏后好」。
	responses []string
	err       error
}

func (f *fakeWorkflowOutputLLM) Call(_ context.Context, prompt string) (string, error) {
	f.prompts = append(f.prompts, prompt)
	if f.err != nil {
		return "", f.err
	}
	if len(f.responses) > 0 {
		next := f.responses[0]
		f.responses = f.responses[1:]
		return next, nil
	}
	return f.response, nil
}

func newWorkflowAdapterTestApp(t *testing.T) (*AppContext, string) {
	t.Helper()
	parent := t.TempDir()
	registry := fs.NewRegistry(filepath.Join(parent, "registry.json"))
	projectPath := filepath.Join(parent, "project")
	if err := mkdirAllForSessionNaming(projectPath); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}
	root, err := registry.Upsert(projectPath)
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	return &AppContext{Dirs: registry}, root.ID
}

func workflowAdapterExec(rootID string, task kanban.Task, node kanban.WorkflowNode, runflowNode kanban.RunflowNode) kanban.WorkflowNodeExecution {
	strategy, key, err := kanban.WorkflowNodeSessionStrategy(node)
	if err != nil {
		panic(err)
	}
	return kanban.WorkflowNodeExecution{
		RootID:              rootID,
		Task:                task,
		Node:                node,
		RunflowNode:         runflowNode,
		SessionStrategy:     strategy,
		SpecifiedSessionKey: key,
		Prompt:              "实现登录页",
	}
}

func TestWorkflowNodeAdapterSessionStrategies(t *testing.T) {
	ctx := context.Background()
	app, rootID := newWorkflowAdapterTestApp(t)
	task := kanban.Task{ID: "task-wf-1", TaskNumber: 7, Name: "工作流任务"}
	node := kanban.WorkflowNode{ID: "build", Name: "实现", Kind: kanban.NodeKindAgent}

	// 显式 new_session：每个节点实例自己的会话，名字带上节点名以区分。
	newSession := func(runID, nodeID string) string {
		t.Helper()
		exec := workflowAdapterExec(rootID, task, node, kanban.RunflowNode{ID: "nr-" + nodeID, RunID: runID, NodeID: nodeID, Attempt: 1})
		exec.SessionStrategy = kanban.SessionStrategyNew
		key, err := app.EnsureWorkflowNodeSession(ctx, exec)
		if err != nil {
			t.Fatalf("new_session %s: %v", nodeID, err)
		}
		return key
	}
	nodeFirst := newSession("run-per-node", "build")
	if got := sessionNameForTest(t, app, rootID, nodeFirst); got != "工作流任务 / #7 · 实现" {
		t.Fatalf("new_session session name = %q, want 工作流任务 / #7 · 实现", got)
	}
	if nodeSecond := newSession("run-per-node", "review"); nodeSecond == nodeFirst {
		t.Fatal("new_session reused another node run's session")
	}
	// Resume: the RunflowNode already has a bound session, so keep it.
	resumed := workflowAdapterExec(rootID, task, node, kanban.RunflowNode{ID: "nr-1", RunID: "run-1", NodeID: "build", Attempt: 1, SessionKey: nodeFirst})
	resumed.SessionStrategy = kanban.SessionStrategyNew
	got, err := app.EnsureWorkflowNodeSession(ctx, resumed)
	if err != nil || got != nodeFirst {
		t.Fatalf("new_session resume = %q err=%v, want %q", got, err, nodeFirst)
	}

	// specified_session 绑到指名的已有会话，即使这个节点还没绑定过 —— 共享会话
	// 就是这么来的：几个节点各自指名同一个 key（plan §8.4）。
	specified := workflowAdapterExec(rootID, task, node, kanban.RunflowNode{ID: "nr-4", RunID: "run-1", NodeID: "review", Attempt: 3})
	specified.SessionStrategy = kanban.SessionStrategySpecified
	specified.SpecifiedSessionKey = nodeFirst
	got, err = app.EnsureWorkflowNodeSession(ctx, specified)
	if err != nil || got != nodeFirst {
		t.Fatalf("specified_session = %q err=%v, want %q", got, err, nodeFirst)
	}
	// 指名的会话不存在：显式失败，不静默另起一条。
	missing := workflowAdapterExec(rootID, task, node, kanban.RunflowNode{ID: "nr-6", RunID: "run-1", NodeID: "build", Attempt: 1})
	missing.SessionStrategy = kanban.SessionStrategySpecified
	missing.SpecifiedSessionKey = "session-that-is-not-there"
	if got, err = app.EnsureWorkflowNodeSession(ctx, missing); err == nil {
		t.Fatalf("specified_session with a missing session = %q, want an error", got)
	}
	// optional 的指定会话只是「有就用」：内置单节点并入任务主会话时带它，主会话被删
	// 不该让任务彻底不能留言。
	optional := workflowAdapterExec(rootID, task, node, kanban.RunflowNode{ID: "nr-5", RunID: "run-1", NodeID: "build", Attempt: 1})
	optional.SessionStrategy = kanban.SessionStrategySpecified
	optional.SpecifiedSessionKey = "task-main-that-is-gone"
	optional.SpecifiedSessionOptional = true
	got, err = app.EnsureWorkflowNodeSession(ctx, optional)
	if err != nil || got == "" || got == missing.SpecifiedSessionKey {
		t.Fatalf("optional specified_session = %q err=%v, want a fresh session", got, err)
	}
}

// 同一条任务、同一个节点，两轮不同留言必须得到不同的会话名 —— 否则会话列表
// 里一排「任务名 / #N · 节点名」，用户分不出哪条是哪一轮（任务 #87 第 3 条）。
func TestWorkflowNodeAdapterSessionNamesDifferPerRound(t *testing.T) {
	ctx := context.Background()
	app, rootID := newWorkflowAdapterTestApp(t)
	task := kanban.Task{ID: "task-wf-name", TaskNumber: 12, Name: "任务详情面板修改"}
	node := kanban.WorkflowNode{ID: "build", Name: "实现", Kind: kanban.NodeKindAgent}

	round := func(runflowNodeID, userInput string) string {
		t.Helper()
		exec := workflowAdapterExec(rootID, task, node, kanban.RunflowNode{ID: runflowNodeID, RunID: "run-" + runflowNodeID, NodeID: "build", Attempt: 1})
		exec.UserInput = userInput
		key, err := app.EnsureWorkflowNodeSession(ctx, exec)
		if err != nil {
			t.Fatalf("ensure %s: %v", runflowNodeID, err)
		}
		return sessionNameForTest(t, app, rootID, key)
	}

	first := round("nr-1", "把运行视图改成多轮展示")
	second := round("nr-2", "再补一个会话图标")
	if first == second {
		t.Fatalf("two rounds share the same session name %q", first)
	}
	if !strings.Contains(first, "把运行视图改成多轮展示") || !strings.Contains(second, "再补一个会话图标") {
		t.Fatalf("names must carry the triggering message: %q / %q", first, second)
	}
}

// 重试是同一条留言、同一个节点、新的 attempt：节点名与留言都一样，只有 attempt
// 不同。线上出现过（task_94ec32d 的 execute 重试），两个会话名必须仍能分开。
func TestWorkflowNodeAdapterSessionNamesDifferPerAttempt(t *testing.T) {
	ctx := context.Background()
	app, rootID := newWorkflowAdapterTestApp(t)
	task := kanban.Task{ID: "task-wf-attempt", TaskNumber: 13, Name: "收尾"}
	node := kanban.WorkflowNode{ID: "execute", Name: "执行", Kind: kanban.NodeKindAgent}

	attempt := func(runflowNodeID string, n int) string {
		t.Helper()
		exec := workflowAdapterExec(rootID, task, node, kanban.RunflowNode{ID: runflowNodeID, RunID: "run-attempt", NodeID: "execute", Attempt: n})
		// 重试标记属于「每节点一条会话」的语义；run 策略下重试回到同一条 Run
		// 会话（那正是默认要的行为），所以这里显式 per_node 来钉命名规则。
		exec.SessionStrategy = kanban.SessionStrategyNew
		exec.UserInput = "请提交修改"
		key, err := app.EnsureWorkflowNodeSession(ctx, exec)
		if err != nil {
			t.Fatalf("ensure %s: %v", runflowNodeID, err)
		}
		return sessionNameForTest(t, app, rootID, key)
	}

	first := attempt("nr-a1", 1)
	retry := attempt("nr-a2", 2)
	if first == retry {
		t.Fatalf("retry reused the first attempt's name %q", first)
	}
	if !strings.Contains(retry, "第2次") {
		t.Fatalf("retry name %q must carry the attempt marker", retry)
	}
	if strings.Contains(first, "第1次") {
		t.Fatalf("first attempt name %q must stay clean", first)
	}
}

func TestWorkflowNodeAdapterWorkerAnswersNaturallyAndRouterNormalizes(t *testing.T) {
	app, rootID := newWorkflowAdapterTestApp(t)
	var captured workflowTurnRequest
	app.workflowTurnOverride = func(_ context.Context, req workflowTurnRequest) (string, error) {
		captured = req
		return "登录页已经实现，改了 login.tsx 和 auth.ts，验证通过。", nil
	}
	llm := &fakeWorkflowOutputLLM{response: `{"outcome":"done","output":{"summary":"登录页已实现并通过验证。"},"reason":""}`}
	app.SetWorkflowOutputLLM(llm)
	node := kanban.WorkflowNode{ID: "build", Name: "实现", Kind: kanban.NodeKindAgent, Params: map[string]any{
		"prompt":          "实现登录页",
		"agent":           "codex",
		"harness":         "codex-cli",
		"model":           "gpt-5.1-codex",
		"mode":            "edit",
		"effort":          "high",
		"fast_service":    "ON",
		"plan_mode":       true,
		"unrelated_param": "ignored",
	}}
	exec := workflowAdapterExec(rootID, kanban.Task{ID: "task-wf-2", TaskNumber: 9, Name: "登录页"}, node,
		kanban.RunflowNode{ID: "nr-9", RunID: "run-2", NodeID: "build", Attempt: 1, SessionKey: "sess-wf-9"})

	result, err := app.RunWorkflowNode(context.Background(), exec)
	if err != nil {
		t.Fatalf("RunWorkflowNode: %v", err)
	}
	if result.Outcome != kanban.WorkflowNodeDone || result.SessionKey != "sess-wf-9" {
		t.Fatalf("result = %#v", result)
	}
	if got := result.Output["summary"]; got != "登录页已实现并通过验证。" {
		t.Fatalf("summary = %#v, want router-normalized summary", got)
	}
	if result.StartedAt.IsZero() || result.FinishedAt.IsZero() {
		t.Fatal("workflow result is missing start/finish evidence")
	}
	if captured.SessionKey != "sess-wf-9" || captured.RootID != rootID {
		t.Fatalf("turn scope = %#v", captured)
	}
	if captured.Agent != "codex" || captured.Model != "gpt-5.1-codex" || captured.Mode != "edit" ||
		captured.Effort != "high" || captured.FastService != "on" || !captured.PlanMode {
		t.Fatalf("node profile not forwarded: %#v", captured)
	}
	// The worker gets the task prompt only. It must not be asked to emit a JSON
	// envelope; that conversion belongs to the Router layer.
	if captured.Prompt != "实现登录页" {
		t.Fatalf("worker prompt = %q, want the configured prompt without an output contract", captured.Prompt)
	}
	if len(llm.prompts) != 1 {
		t.Fatalf("normalizer calls = %d, want 1", len(llm.prompts))
	}
	prompt := llm.prompts[0]
	for _, want := range []string{"实现登录页", "登录页已经实现", "summary"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("normalizer prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestWorkflowNodeAdapterRouterCanParkBlockedNode(t *testing.T) {
	app, rootID := newWorkflowAdapterTestApp(t)
	app.workflowTurnOverride = func(context.Context, workflowTurnRequest) (string, error) {
		return "缺少 API key，我没法继续。", nil
	}
	app.SetWorkflowOutputLLM(&fakeWorkflowOutputLLM{
		response: `{"outcome":"blocked","reason":"缺少 API key"}`,
	})
	exec := workflowAdapterExec(rootID, kanban.Task{ID: "task-wf-blocked"}, kanban.WorkflowNode{ID: "build", Kind: kanban.NodeKindAgent},
		kanban.RunflowNode{ID: "nr-blocked", RunID: "run-blocked", NodeID: "build", Attempt: 1, SessionKey: "sess-blocked"})
	result, err := app.RunWorkflowNode(context.Background(), exec)
	if err != nil {
		t.Fatalf("RunWorkflowNode: %v", err)
	}
	if result.Outcome != kanban.WorkflowNodeBlocked || result.Reason != "缺少 API key" {
		t.Fatalf("result = %#v, want blocked with reason", result)
	}
}

func TestWorkflowNodeAdapterNormalizerFailureFallsBackToWorkerText(t *testing.T) {
	app, rootID := newWorkflowAdapterTestApp(t)
	app.workflowTurnOverride = func(context.Context, workflowTurnRequest) (string, error) {
		return "已经改好了，测试也过了。", nil
	}
	app.SetWorkflowOutputLLM(&fakeWorkflowOutputLLM{err: errors.New("model unavailable")})
	exec := workflowAdapterExec(rootID, kanban.Task{ID: "task-wf-3"}, kanban.WorkflowNode{ID: "build", Kind: kanban.NodeKindAgent},
		kanban.RunflowNode{ID: "nr-10", RunID: "run-3", NodeID: "build", Attempt: 1, SessionKey: "sess-wf-10"})
	result, err := app.RunWorkflowNode(context.Background(), exec)
	if err != nil {
		t.Fatalf("normalizer failure must not be a transport error: %v", err)
	}
	if result.Outcome != kanban.WorkflowNodeDone {
		t.Fatalf("outcome = %q, want done fallback", result.Outcome)
	}
	if got := result.Output["summary"]; got != "已经改好了，测试也过了。" {
		t.Fatalf("summary = %#v, want raw worker text", got)
	}
}

func TestWorkflowNodeAdapterEmptyWorkerOutputIsSilent(t *testing.T) {
	app, rootID := newWorkflowAdapterTestApp(t)
	app.workflowTurnOverride = func(context.Context, workflowTurnRequest) (string, error) {
		return "   ", nil
	}
	llm := &fakeWorkflowOutputLLM{response: `{"outcome":"done","output":{"summary":"不应该被调用"}}`}
	app.SetWorkflowOutputLLM(llm)
	exec := workflowAdapterExec(rootID, kanban.Task{ID: "task-wf-empty"}, kanban.WorkflowNode{ID: "build", Kind: kanban.NodeKindAgent},
		kanban.RunflowNode{ID: "nr-empty", RunID: "run-empty", NodeID: "build", Attempt: 1, SessionKey: "sess-empty"})
	result, err := app.RunWorkflowNode(context.Background(), exec)
	if err != nil {
		t.Fatalf("RunWorkflowNode: %v", err)
	}
	if result.Outcome != kanban.WorkflowNodeSilent {
		t.Fatalf("outcome = %q, want silent", result.Outcome)
	}
	if len(llm.prompts) != 0 {
		t.Fatalf("normalizer called for empty output: %d prompts", len(llm.prompts))
	}
}

func TestWorkflowNodeAdapterNormalizerSeesDownstreamConditionPaths(t *testing.T) {
	app, rootID := newWorkflowAdapterTestApp(t)
	app.workflowTurnOverride = func(context.Context, workflowTurnRequest) (string, error) {
		return "改了 3 个文件。", nil
	}
	llm := &fakeWorkflowOutputLLM{response: `{"outcome":"done","output":{"summary":"改了 3 个文件。","files":"3"},"reason":""}`}
	app.SetWorkflowOutputLLM(llm)
	exec := workflowAdapterExec(rootID, kanban.Task{ID: "task-wf-cond"}, kanban.WorkflowNode{ID: "build", Kind: kanban.NodeKindAgent},
		kanban.RunflowNode{ID: "nr-cond", RunID: "run-cond", NodeID: "build", Attempt: 1, SessionKey: "sess-cond"})
	exec.Run = &kanban.Runflow{ID: "run-cond", Graph: kanban.WorkflowDefinition{
		Nodes: []kanban.WorkflowNode{
			{ID: "build", Kind: kanban.NodeKindAgent},
			{ID: "decide", Kind: kanban.NodeKindCondition, Params: map[string]any{
				"expression": "build.output.files > 0",
				"routes":     []any{"yes", "no"},
			}},
		},
	}}
	if _, err := app.RunWorkflowNode(context.Background(), exec); err != nil {
		t.Fatalf("RunWorkflowNode: %v", err)
	}
	if len(llm.prompts) != 1 || !strings.Contains(llm.prompts[0], "build.output.files") {
		t.Fatalf("normalizer prompt must expose downstream condition paths:\n%v", llm.prompts)
	}
}

// TestSendWorkflowCommentCarriesNodeAgentProfile pins the T4 D-1 defect: a
// queued user comment is a continuation turn inside the node's session, so it
// must reuse the node's agent profile. Sending without Agent makes the turn
// layer reject the message with "agent required" and the user only sees a
// delivery-failed line.
func TestSendWorkflowCommentCarriesNodeAgentProfile(t *testing.T) {
	app, rootID := newWorkflowAdapterTestApp(t)
	var captured workflowTurnRequest
	app.workflowTurnOverride = func(_ context.Context, req workflowTurnRequest) (string, error) {
		captured = req
		return "", nil
	}
	node := kanban.WorkflowNode{ID: "slow", Name: "长任务", Kind: kanban.NodeKindAgent, Params: map[string]any{
		"agent":        "claude",
		"model":        "sonnet",
		"effort":       "low",
		"fast_service": "ON",
		"plan_mode":    true,
	}}
	exec := workflowAdapterExec(rootID, kanban.Task{ID: "task-wf-comment", TaskNumber: 11, Name: "长任务"}, node,
		kanban.RunflowNode{ID: "nr-comment", RunID: "run-comment", NodeID: "slow", Attempt: 1, SessionKey: "sess-wf-comment"})
	exec.DeliveryID = "delivery-comment-profile"

	if err := app.SendWorkflowComment(context.Background(), exec, "  补充：请在完成后顺便说明耗时。  "); err != nil {
		t.Fatalf("SendWorkflowComment: %v", err)
	}
	if captured.Agent != "claude" || captured.Model != "sonnet" || captured.Effort != "low" ||
		captured.FastService != "on" || !captured.PlanMode {
		t.Fatalf("comment turn lost the node agent profile: %#v", captured)
	}
	if captured.SessionKey != "sess-wf-comment" || captured.RootID != rootID {
		t.Fatalf("comment turn scope = %#v", captured)
	}
	if captured.Prompt != "补充：请在完成后顺便说明耗时。" {
		t.Fatalf("comment prompt = %q, want the trimmed user body", captured.Prompt)
	}
	if captured.DeliveryID != "delivery-comment-profile" {
		t.Fatalf("comment DeliveryID = %q, want delivery-comment-profile", captured.DeliveryID)
	}
}
