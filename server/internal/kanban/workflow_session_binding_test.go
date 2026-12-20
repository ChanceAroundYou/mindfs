package kanban

import (
	"context"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// SessionBinding 的三个来源都能解析；缺省是「未指定」（沿用 session_strategy）。
func TestParseSessionBindingSources(t *testing.T) {
	b, err := ParseSessionBinding(WorkflowNode{ID: "a", Params: map[string]any{}})
	if err != nil || b.Mode != "" {
		t.Fatalf("unspecified = %+v (%v), want zero binding", b, err)
	}
	b, err = ParseSessionBinding(WorkflowNode{ID: "a", Params: map[string]any{"session_binding": "new"}})
	if err != nil || b.Mode != SessionBindingNew {
		t.Fatalf("string new = %+v (%v)", b, err)
	}
	b, err = ParseSessionBinding(WorkflowNode{ID: "a", Params: map[string]any{"session_binding": "runflow_main"}})
	if err != nil || b.Mode != SessionBindingRunflowMain {
		t.Fatalf("string runflow_main = %+v (%v)", b, err)
	}
	b, err = ParseSessionBinding(WorkflowNode{ID: "a", Params: map[string]any{
		"session_binding": map[string]any{"mode": "session_id", "session_id": "sess-9"},
	}})
	if err != nil || b.Mode != SessionBindingSessionID || b.SessionID != "sess-9" {
		t.Fatalf("object session_id = %+v (%v)", b, err)
	}
}

// 绑定缺失或非法必须显式拒绝：session_id 模式没有 ID、未知模式都不是静默新建的理由。
func TestParseSessionBindingRejectsInvalid(t *testing.T) {
	if _, err := ParseSessionBinding(WorkflowNode{ID: "a", Params: map[string]any{
		"session_binding": map[string]any{"mode": "session_id"},
	}}); err == nil {
		t.Fatal("session_id without id must be rejected")
	}
	if _, err := ParseSessionBinding(WorkflowNode{ID: "a", Params: map[string]any{
		"session_binding": map[string]any{"mode": "whatever"},
	}}); err == nil {
		t.Fatal("unknown mode must be rejected")
	}
}

// 节点默认执行档：agent claude、model sonnet；节点与 workflow defaults 的显式
// 选择压过全局默认；显式 default 哨兵保留「交给 harness 自动选」的语义。
func TestAgentProfileDefaultsAgentClaudeModelSonnet(t *testing.T) {
	plain := WorkflowDefinition{}.AgentProfileFor(WorkflowNode{
		ID: "a", Kind: NodeKindAgent, Params: map[string]any{"prompt": "do"},
	})
	if plain.Agent != "claude" || plain.Model != "sonnet" {
		t.Fatalf("plain profile = %+v, want claude/sonnet", plain)
	}
	overridden := WorkflowNode{ID: "a", Kind: NodeKindAgent, Params: map[string]any{
		"prompt": "do", "agent": "codex", "model": "opus",
	}}
	got := WorkflowDefinition{}.AgentProfileFor(overridden)
	if got.Agent != "codex" || got.Model != "opus" {
		t.Fatalf("override profile = %+v, want codex/opus", got)
	}
	def := WorkflowDefinition{Defaults: &WorkflowDefaults{Model: "haiku"}}
	got = def.AgentProfileFor(WorkflowNode{ID: "a", Kind: NodeKindAgent, Params: map[string]any{"prompt": "do"}})
	if got.Model != "haiku" {
		t.Fatalf("workflow default model = %q, want haiku to beat global sonnet", got.Model)
	}
	sentinel := WorkflowNode{ID: "a", Kind: NodeKindAgent, Params: map[string]any{"prompt": "do", "model": "default"}}
	sentinelProfile := WorkflowDefinition{}.AgentProfileFor(sentinel)
	if sentinelProfile.Model != workflowModelDefault {
		t.Fatalf("explicit default sentinel = %q, want it preserved", sentinelProfile.Model)
	}
}

type bindingFakeRunner struct {
	exec WorkflowNodeExecution
}

func (f *bindingFakeRunner) EnsureWorkflowNodeSession(_ context.Context, exec WorkflowNodeExecution) (string, error) {
	f.exec = exec
	if strings.TrimSpace(exec.BoundSessionKey) != "" {
		return strings.TrimSpace(exec.BoundSessionKey), nil
	}
	return "wf-session-a", nil
}

func (f *bindingFakeRunner) RunWorkflowNode(_ context.Context, _ WorkflowNodeExecution) (WorkflowNodeResult, error) {
	return WorkflowNodeResult{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "ok"}}, nil
}

// 显式 session_id 绑定原样带到执行档（BoundSessionKey），存在性校验在适配器层。
func TestExplicitSessionBindingReachesExecution(t *testing.T) {
	svc := NewService(nil)
	svc.SetWriterGate(NewWriterGate())
	runner := &bindingFakeRunner{}
	svc.SetWorkflowNodeRunner(runner)
	store, rootID := sessionBindingStore(t)
	ctx := context.Background()
	task := seedSessionBindingTask(t, ctx, store, rootID)
	run := seedSessionBindingRun(t, ctx, store, task.ID)
	node := WorkflowNode{ID: "a", Name: "A", Kind: NodeKindAgent, Params: map[string]any{
		"prompt":          "do",
		"session_binding": map[string]any{"mode": "session_id", "session_id": "sess-9"},
	}}
	if _, err := svc.StartWorkflowNode(ctx, store, run, node, RunflowNode{ID: "nr-1", RunID: run.ID, NodeID: "a", Attempt: 1}); err != nil {
		t.Fatalf("start: %v", err)
	}
	if runner.exec.BoundSessionKey != "sess-9" {
		t.Fatalf("BoundSessionKey = %q, want sess-9", runner.exec.BoundSessionKey)
	}
}

type sharedSessionFakeRunner struct {
	execs []WorkflowNodeExecution
}

func (f *sharedSessionFakeRunner) EnsureWorkflowNodeSession(_ context.Context, exec WorkflowNodeExecution) (string, error) {
	// 指名的会话就是那条；其余每个节点各自一条。
	if exec.SessionStrategy == SessionStrategySpecified && strings.TrimSpace(exec.SpecifiedSessionKey) != "" {
		return strings.TrimSpace(exec.SpecifiedSessionKey), nil
	}
	return "wf-session-" + exec.Node.ID, nil
}

func (f *sharedSessionFakeRunner) RunWorkflowNode(_ context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
	// RunflowNode.SessionKey 在这里才绑定完成，捕获点必须在 Run 而不是 Ensure。
	f.execs = append(f.execs, exec)
	return WorkflowNodeResult{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "ok"}}, nil
}

// 首个可运行节点的实际会话建立 Task 主会话；后续节点显式选新会话不改变主会话；
// 显式变更主会话后 Ensure 不再回写。
func TestFirstExecutableNodeEstablishesTaskMainSession(t *testing.T) {
	svc := NewService(nil)
	svc.SetWriterGate(NewWriterGate())
	svc.SetWorkflowNodeRunner(&sharedSessionFakeRunner{})
	store, rootID := sessionBindingStore(t)
	ctx := context.Background()
	task := seedSessionBindingTask(t, ctx, store, rootID)
	run := seedSessionBindingRun(t, ctx, store, task.ID)

	first := WorkflowNode{ID: "a", Name: "A", Kind: NodeKindAgent, Params: map[string]any{"prompt": "do"}}
	if _, err := svc.StartWorkflowNode(ctx, store, run, first, RunflowNode{ID: "nr-a1", RunID: run.ID, NodeID: "a", Attempt: 1}); err != nil {
		t.Fatalf("first node: %v", err)
	}
	got, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.MainSessionKey != "wf-session-a" {
		t.Fatalf("MainSessionKey = %q, want the first node's session wf-session-a", got.MainSessionKey)
	}

	// 第二个节点显式选新会话：它自己用新会话，但主会话不被顶掉。
	second := WorkflowNode{ID: "b", Name: "B", Kind: NodeKindAgent, Params: map[string]any{
		"prompt": "do", "session_binding": "new",
	}}
	if _, err := svc.StartWorkflowNode(ctx, store, run, second, RunflowNode{ID: "nr-b1", RunID: run.ID, NodeID: "b", Attempt: 1}); err != nil {
		t.Fatalf("second node: %v", err)
	}
	got, _ = store.GetTask(ctx, task.ID)
	if got.MainSessionKey != "wf-session-a" {
		t.Fatalf("MainSessionKey = %q after node-local new session, want it unchanged", got.MainSessionKey)
	}

	// Router 显式变更主会话后，后续 Ensure 不回写。
	got.MainSessionKey = "sess-explicit"
	got.UpdatedAt = time.Now().UTC()
	if err := store.UpdateTask(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureTaskMainSession(ctx, task.ID, "sess-late"); err != nil {
		t.Fatalf("ensure after explicit change: %v", err)
	}
	got, _ = store.GetTask(ctx, task.ID)
	if got.MainSessionKey != "sess-explicit" {
		t.Fatalf("MainSessionKey = %q, want explicit change to stand", got.MainSessionKey)
	}
}

// runflow_main 是遗留的绑定值：它指的是「一轮 Run 共用的会话」，那条会话随
// session_strategy=run 一起删掉了（plan §8.1 只保留 new_session / specified_session）。
// 现在它不再抢答策略 —— 要共享就两个节点各自 specified_session 到同一个 key。
func TestRunflowMainBindingNoLongerSharesSession(t *testing.T) {
	svc := NewService(nil)
	svc.SetWriterGate(NewWriterGate())
	runner := &sharedSessionFakeRunner{}
	svc.SetWorkflowNodeRunner(runner)
	store, rootID := sessionBindingStore(t)
	ctx := context.Background()
	task := seedSessionBindingTask(t, ctx, store, rootID)
	run := seedSessionBindingRun(t, ctx, store, task.ID)

	bound := WorkflowNode{ID: "a", Name: "A", Kind: NodeKindAgent, Params: map[string]any{
		"prompt": "do", "session_binding": "runflow_main",
	}}
	if _, err := svc.StartWorkflowNode(ctx, store, run, bound, RunflowNode{ID: "nr-a1", RunID: run.ID, NodeID: "a", Attempt: 1}); err != nil {
		t.Fatalf("node a: %v", err)
	}
	nodeB := WorkflowNode{ID: "b", Name: "B", Kind: NodeKindAgent, Params: map[string]any{
		"prompt":                             "do",
		"session_binding":                    "runflow_main",
		WorkflowNodeSessionStrategyParam:     SessionStrategySpecified,
		WorkflowNodeSpecifiedSessionKeyParam: "sess-shared",
	}}
	if _, err := svc.StartWorkflowNode(ctx, store, run, nodeB, RunflowNode{ID: "nr-b1", RunID: run.ID, NodeID: "b", Attempt: 1}); err != nil {
		t.Fatalf("node b: %v", err)
	}
	if len(runner.execs) != 2 {
		t.Fatalf("execs = %d, want 2", len(runner.execs))
	}
	// runflow_main 不共享：没指名的节点自己一条，指名会话的那条才是共享的结果。
	if got := strings.TrimSpace(runner.execs[0].RunflowNode.SessionKey); got != "wf-session-a" {
		t.Fatalf("node a session = %q, want its own wf-session-a", got)
	}
	if got := strings.TrimSpace(runner.execs[1].RunflowNode.SessionKey); got != "sess-shared" {
		t.Fatalf("node b session = %q, want the specified sess-shared", got)
	}
}

func sessionBindingStore(t *testing.T) (*TaskStore, string) {
	t.Helper()
	root := fs.NewRootInfo("wf-session-binding", "wf-session-binding", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return store, root.ID
}

func seedSessionBindingTask(t *testing.T, ctx context.Context, store *TaskStore, rootID string) Task {
	t.Helper()
	task := Task{ID: "wf-session-binding-task", RootID: rootID, Status: StatusPending}
	if _, err := store.CreateTask(ctx, task, TaskEvent{ID: "ev-1", TaskID: task.ID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return task
}

func seedSessionBindingRun(t *testing.T, ctx context.Context, store *TaskStore, taskID string) *Runflow {
	t.Helper()
	run := &Runflow{ID: "wf-session-binding-run", TaskID: taskID, Revision: 1,
		Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "a", Kind: NodeKindAgent, Params: map[string]any{"prompt": "do"}}}}}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateRunflowAndSetEngine: %v", err)
	}
	return run
}
