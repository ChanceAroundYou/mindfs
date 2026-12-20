package kanban

import (
	"context"
	"strings"
	"testing"

	"mindfs/server/internal/fs"
)

type fakeWorkflowNodeRunner struct {
	ensureCalls int
	runCalls    int
	exec        WorkflowNodeExecution
	result      WorkflowNodeResult
}

func (f *fakeWorkflowNodeRunner) EnsureWorkflowNodeSession(_ context.Context, exec WorkflowNodeExecution) (string, error) {
	f.ensureCalls++
	f.exec = exec
	return "wf-session-1", nil
}

func (f *fakeWorkflowNodeRunner) RunWorkflowNode(_ context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
	f.runCalls++
	f.exec = exec
	return f.result, nil
}

func TestWorkflowAgentNodeUsesWorkflowRunner(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("wf-runner-root", "wf-runner-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	defer store.Close()
	if _, err := store.CreateTask(ctx, Task{ID: "wf-runner-task", RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: "wf-runner-event", TaskID: "wf-runner-task", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	run := &Runflow{ID: "wf-runner-run", TaskID: "wf-runner-task", Revision: 1,
		Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现登录页"}}}}}
	// Run 必须是持久化的行：执行期要从库里读 Run 与 Task —— 生产路径里 Run 本来就
	// 由 driver 读出来。
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateRunflowAndSetEngine: %v", err)
	}
	node := run.Graph.Nodes[0]
	runflowNode := RunflowNode{ID: "nr-build", RunID: run.ID, NodeID: "build", LoopPath: "l/2", Iteration: 1, Attempt: 2, Status: RunflowNodeQueued}

	wf := &fakeWorkflowNodeRunner{result: WorkflowNodeResult{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "ok"}}}
	svc := NewService(nil)
	svc.SetRunner(&fakeRunner{})
	svc.SetWorkflowNodeRunner(wf)

	result, err := svc.StartWorkflowNode(ctx, store, run, node, runflowNode)
	if err != nil {
		t.Fatalf("StartWorkflowNode: %v", err)
	}
	if wf.ensureCalls != 1 || wf.runCalls != 1 {
		t.Fatalf("workflow runner calls ensure=%d run=%d, want 1/1", wf.ensureCalls, wf.runCalls)
	}
	got := wf.exec
	if got.RunflowNode.ID != runflowNode.ID || got.RunflowNode.RunID != run.ID || got.RunflowNode.NodeID != node.ID ||
		got.RunflowNode.LoopPath != "l/2" || got.RunflowNode.Iteration != 1 || got.RunflowNode.Attempt != 2 {
		t.Fatalf("runner received RunflowNode %#v, want exact identity %#v", got.RunflowNode, runflowNode)
	}
	if got.RunflowNode.SessionKey != "wf-session-1" || got.Prompt != "实现登录页" || got.SessionStrategy != SessionStrategyNew {
		t.Fatalf("runner exec = %#v", got)
	}
	if got.Task.ID != "wf-runner-task" || got.RootID != root.ID {
		t.Fatalf("runner task scope = %q root=%q", got.Task.ID, got.RootID)
	}
	if result.Outcome != WorkflowNodeDone || result.Output["summary"] != "ok" || result.SessionKey != "wf-session-1" {
		t.Fatalf("result = %#v", result)
	}
}

func TestWorkflowNodeExplicitNewSessionOverridesSpecifiedPolicy(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("wf-new-session-root", "wf-new-session-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	defer store.Close()
	if _, err := store.CreateTask(ctx, Task{ID: "wf-new-session-task", RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: "wf-new-session-event", TaskID: "wf-new-session-task", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	run := &Runflow{ID: "wf-new-session-run", TaskID: "wf-new-session-task", Revision: 1,
		Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "build", Kind: NodeKindAgent,
			Params: map[string]any{"prompt": "build", "session_strategy": "specified_session", "specified_session_key": "sess-node"}}}}}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateRunflowAndSetEngine: %v", err)
	}
	node := run.Graph.Nodes[0]
	runflowNode := RunflowNode{ID: "nr-new-session", RunID: run.ID, NodeID: "build", Attempt: 2, Status: RunflowNodeQueued,
		Input: map[string]any{workflowNodeSessionModeKey: RouterSessionModeNew}}
	wf := &fakeWorkflowNodeRunner{result: WorkflowNodeResult{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "ok"}}}
	svc := NewService(nil)
	svc.SetRunner(&fakeRunner{})
	svc.SetWorkflowNodeRunner(wf)
	if _, err := svc.StartWorkflowNode(ctx, store, run, node, runflowNode); err != nil {
		t.Fatalf("StartWorkflowNode: %v", err)
	}
	if wf.exec.SessionStrategy != SessionStrategyNew || wf.exec.SpecifiedSessionKey != "" {
		t.Fatalf("exec = %q/%q, want %q/\"\" when Router explicitly requested a new session",
			wf.exec.SessionStrategy, wf.exec.SpecifiedSessionKey, SessionStrategyNew)
	}
}

func TestWorkflowNodeSessionStrategyExplicitValues(t *testing.T) {
	cases := []struct {
		param   string
		key     string
		want    SessionStrategy
		wantKey string
	}{
		// 未配置落 new_session：节点默认各自独立会话，避免并行节点抢同一会话。
		{"", "", SessionStrategyNew, ""},
		{"new_session", "", SessionStrategyNew, ""},
		{"specified_session", "sess-9", SessionStrategySpecified, "sess-9"},
		// 指名会话时多余的 key 被忽略：new_session 不绑任何东西。
		{"new_session", "sess-9", SessionStrategyNew, ""},
	}
	for _, tc := range cases {
		node := WorkflowNode{ID: "n", Kind: NodeKindAgent, Params: map[string]any{"session_strategy": tc.param, "specified_session_key": tc.key}}
		if got, key, err := WorkflowNodeSessionStrategy(node); err != nil || got != tc.want || key != tc.wantKey {
			t.Fatalf("strategy(%q) = %q/%q, want %q/%q (%v)", tc.param, got, key, tc.want, tc.wantKey, err)
		}
	}
}

// 旧策略名与不认识的值一律明确拒绝，不静默回落成 new_session —— 回落会把
// 「一轮共用一条会话」「并进任务主会话」的定义悄悄改掉，用户看不到任何提示。
func TestWorkflowNodeSessionStrategyRejectsUnknownValues(t *testing.T) {
	for _, param := range []string{"always_new", "per_node", "run", "task_main", "same_stage", "something_else"} {
		node := WorkflowNode{ID: "n", Kind: NodeKindAgent, Params: map[string]any{"session_strategy": param}}
		if _, _, err := WorkflowNodeSessionStrategy(node); err == nil {
			t.Fatalf("strategy(%q) must be rejected", param)
		}
	}
}

func TestWorkflowAgentNodeRequiresPrompt(t *testing.T) {
	svc := NewService(nil)
	svc.SetWorkflowNodeRunner(&fakeWorkflowNodeRunner{})
	_, err := svc.StartWorkflowNode(context.Background(), &TaskStore{}, &Runflow{ID: "r", TaskID: "t"}, WorkflowNode{ID: "n", Kind: NodeKindAgent}, RunflowNode{ID: "nr", RunID: "r", NodeID: "n"})
	if err == nil || !strings.Contains(err.Error(), "params.prompt") {
		t.Fatalf("missing prompt err = %v", err)
	}
}

func TestParseWorkflowNodeEnvelopeStrictness(t *testing.T) {
	valid, err := ParseWorkflowNodeEnvelope(`{"outcome":"done","output":{"files":2},"reason":""}`)
	if err != nil {
		t.Fatalf("valid envelope: %v", err)
	}
	if valid.Outcome != WorkflowNodeDone || valid.Output["files"] != float64(2) {
		t.Fatalf("valid result = %#v", valid)
	}
	blocked, err := ParseWorkflowNodeEnvelope(`{"outcome":"blocked","reason":"缺权限"}`)
	if err != nil || blocked.Outcome != WorkflowNodeBlocked || blocked.Reason != "缺权限" {
		t.Fatalf("blocked = %#v err=%v", blocked, err)
	}
	if _, err := ParseWorkflowNodeEnvelope(`{"outcome":"blocked"}`); err == nil {
		t.Fatal("blocked without reason must fail")
	}
	if _, err := ParseWorkflowNodeEnvelope(`{"outcome":"maybe"}`); err == nil {
		t.Fatal("invalid outcome must fail")
	}
	if _, err := ParseWorkflowNodeEnvelope("完成了"); err == nil {
		t.Fatal("plain text must not be auto-wrapped")
	}
	if _, err := ParseWorkflowNodeEnvelope(`{"outcome":"done","extra":1}`); err == nil {
		t.Fatal("unknown field must fail")
	}
	if _, err := ParseWorkflowNodeEnvelope(""); err == nil {
		t.Fatal("empty output must fail")
	}
}

// 真实 Agent 的回复很少是「纯净的一个 JSON」：会先解释两句、套 markdown 代码块，
// 甚至因为本机 Stop hook 追加一段而出现多个 JSON 对象（2026-11-14 隔离实例实测）。
// 解析规则因此放宽为「扫描出所有 JSON 对象，取最后一个能通过严格校验的 envelope」，
// 字段与 outcome 的严格性不变。
func TestParseWorkflowNodeEnvelopeToleratesSurroundingText(t *testing.T) {
	prose, err := ParseWorkflowNodeEnvelope("已经改好了。\n" + `{"outcome":"done","output":{"files":["a.ts"]}}` + "\n收工。")
	if err != nil {
		t.Fatalf("prose around envelope: %v", err)
	}
	if prose.Outcome != WorkflowNodeDone {
		t.Fatalf("prose result = %#v", prose)
	}

	fenced, err := ParseWorkflowNodeEnvelope("说明：\n```json\n" + `{"outcome":"done","output":{"files":["b.ts"]}}` + "\n```")
	if err != nil {
		t.Fatalf("fenced envelope: %v", err)
	}
	if fenced.Outcome != WorkflowNodeDone {
		t.Fatalf("fenced result = %#v", fenced)
	}

	multi, err := ParseWorkflowNodeEnvelope(
		`{"outcome":"done","output":{"step":1}}` + "\n\n" +
			`{"outcome":"done","output":{"step":2}}`)
	if err != nil {
		t.Fatalf("concatenated envelopes: %v", err)
	}
	if multi.Output["step"] != float64(2) {
		t.Fatalf("concatenated result = %#v, want the last valid envelope", multi)
	}

	// 最后一个 JSON 对象不是 envelope（例如 hook 的附加反馈）时，退回前一个合法的。
	fallback, err := ParseWorkflowNodeEnvelope(`{"outcome":"done","output":{"n":1}}{"note":"hook feedback"}`)
	if err != nil {
		t.Fatalf("invalid trailing object: %v", err)
	}
	if fallback.Output["n"] != float64(1) {
		t.Fatalf("fallback result = %#v", fallback)
	}

	// 字符串里的花括号不能把对象提前截断。
	braces, err := ParseWorkflowNodeEnvelope(`{"outcome":"done","output":{"note":"a } b { c"}}`)
	if err != nil {
		t.Fatalf("braces inside string: %v", err)
	}
	if braces.Output["note"] != "a } b { c" {
		t.Fatalf("braces result = %#v", braces)
	}

	// 没有任何 JSON 对象仍然是错，且错误要说清楚没有找到 envelope。
	if _, err := ParseWorkflowNodeEnvelope("只有一段大白话"); err == nil {
		t.Fatal("text without any JSON object must fail")
	}
	// 有 JSON 对象但都不合法也仍然是错：宽松只针对包裹文本，不放宽 schema。
	if _, err := ParseWorkflowNodeEnvelope(`{"note":"x"}{"outcome":"maybe"}`); err == nil {
		t.Fatal("invalid envelope candidates must fail")
	}
}

// 独立树节点的会话**绝不能**跨 workspace 复用。
//
// 隔离实例 7434 的现场（worktree=independent、其余全默认）：任务树里的节点会话先
// 打开，CLI 进程的 cwd 在那一刻就固定了；独立节点沿用同一个会话，于是它的 agent
// 回合仍在任务树里跑 —— node.txt 写进任务树、独立树空转、合并时无可合并，
// `w2 → w1` 名存实亡。每棵独立树都是一次新 attempt 的新目录，跨 attempt 复用同样会
// 落在旧树上，所以一律开新会话 —— 指名一条会话也不例外。
func TestWorkflowNodeSessionStrategyIndependentWorktreeAlwaysNew(t *testing.T) {
	for _, param := range []string{"", "new_session", "specified_session"} {
		params := map[string]any{"session_strategy": param, "worktree": "independent"}
		if param == "specified_session" {
			params["specified_session_key"] = "sess-1"
		}
		node := WorkflowNode{ID: "n", Kind: NodeKindAgent, Params: params}
		got, key, err := WorkflowNodeSessionStrategy(node)
		if err != nil || got != SessionStrategyNew || key != "" {
			t.Fatalf("independent node strategy(%q) = %q/%q, want %q/\"\" (%v)", param, got, key, SessionStrategyNew, err)
		}
	}
	// 共享节点不受影响：缺省仍是每个节点自己的会话。
	shared := WorkflowNode{ID: "n", Kind: NodeKindAgent, Params: map[string]any{}}
	if got, _, err := WorkflowNodeSessionStrategy(shared); err != nil || got != SessionStrategyNew {
		t.Fatalf("shared node default strategy = %q, want %q (%v)", got, SessionStrategyNew, err)
	}
}
