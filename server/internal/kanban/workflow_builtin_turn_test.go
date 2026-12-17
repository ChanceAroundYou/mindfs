package kanban

// 内置单节点 Workflow（Task 8）：普通留言与显式「不用 workflow」都走 Runflow，
// 不再有直连回落；执行档是运行参数，会话默认并入任务主会话。

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

type recordingWorkflowExecutor struct {
	mu   sync.Mutex
	runs []*WorkflowRun
	done chan struct{}
	err  error
}

func (e *recordingWorkflowExecutor) ExecuteActivityWorkflow(_ context.Context, _ Task, run *WorkflowRun) error {
	e.mu.Lock()
	e.runs = append(e.runs, run)
	e.mu.Unlock()
	if e.done != nil {
		select {
		case <-e.done:
		default:
			close(e.done)
		}
	}
	return e.err
}

func (e *recordingWorkflowExecutor) waitExecuted(t *testing.T) {
	t.Helper()
	if e.done == nil {
		return
	}
	select {
	case <-e.done:
	case <-time.After(2 * time.Second):
		t.Fatal("workflow executor was never invoked")
	}
}

type countingDirectExecutor struct {
	mu    sync.Mutex
	calls int
}

func (d *countingDirectExecutor) RunDirectActivity(context.Context, Task, string) (string, error) {
	d.mu.Lock()
	d.calls++
	d.mu.Unlock()
	return "direct reply", nil
}

func (d *countingDirectExecutor) RunDirectActivityWithAgent(ctx context.Context, task Task, body, agent string) (string, error) {
	return d.RunDirectActivity(ctx, task, body)
}

func (d *countingDirectExecutor) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

type builtinTurnFixture struct {
	store     *TaskStore
	workflows *WorkflowStore
	svc       *ActivityService
	task      Task
	exec      *recordingWorkflowExecutor
	direct    *countingDirectExecutor
	root      fs.RootInfo
}

func newBuiltinTurnFixture(t *testing.T, llm LLMClient) *builtinTurnFixture {
	t.Helper()
	root := fs.NewRootInfo("builtin-turn", "builtin-turn", t.TempDir())
	store, err := NewTaskStore(root)
	must(t, err, "NewTaskStore")
	t.Cleanup(func() { _ = store.Close() })
	task, err := store.CreateTask(context.Background(),
		Task{ID: "task-builtin", RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: "task-builtin-event", TaskID: "task-builtin", Type: "created"})
	must(t, err, "CreateTask")
	workflows := newWorkflowStore(t.TempDir())
	svc := NewActivityService(store, workflows, NewWorkflowRecommender(workflows, llm))
	exec := &recordingWorkflowExecutor{done: make(chan struct{})}
	svc.SetWorkflowExecutor(exec)
	direct := &countingDirectExecutor{}
	svc.SetDirectExecutor(direct)
	return &builtinTurnFixture{store: store, workflows: workflows, svc: svc, task: task, exec: exec, direct: direct, root: root}
}

func (f *builtinTurnFixture) runflow(t *testing.T) *WorkflowRun {
	t.Helper()
	run, err := f.store.WorkflowRunForTask(context.Background(), f.task.ID)
	must(t, err, "WorkflowRunForTask")
	return run
}

func TestOrdinaryMessageChoiceDisabledCreatesBuiltInRunflow(t *testing.T) {
	ctx := context.Background()
	f := newBuiltinTurnFixture(t, fakeWorkflowLLM{})
	_, agentAct, err := f.svc.CreateUserActivity(ctx, f.task.ID, "帮我改登录页", CommentWorkflowChoiceDisabled, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	if f.direct.count() != 0 {
		t.Fatalf("direct executor invoked %d times, want 0 (built-in workflow must replace direct)", f.direct.count())
	}
	f.exec.waitExecuted(t)
	run := f.runflow(t)
	if run.WorkflowID != WorkflowBuiltInID {
		t.Fatalf("run workflow_id = %q, want %q", run.WorkflowID, WorkflowBuiltInID)
	}
	if run.Version != "" {
		t.Fatalf("built-in run must not carry a legacy version, got %q", run.Version)
	}
	if len(run.Graph.Nodes) != 1 {
		t.Fatalf("built-in graph nodes = %d, want 1", len(run.Graph.Nodes))
	}
	node := run.Graph.Nodes[0]
	if node.Kind != NodeKindAgent {
		t.Fatalf("node kind = %q, want agent", node.Kind)
	}
	if got := node.Params["session_reuse_policy"]; got != SessionReuseTaskMain {
		t.Fatalf("session_reuse_policy = %v, want %q", got, SessionReuseTaskMain)
	}
	if agentAct.RunID != run.ID {
		t.Fatalf("agent activity run_id = %q, want %q", agentAct.RunID, run.ID)
	}
}

func TestBuiltInRunflowCarriesTurnSelection(t *testing.T) {
	ctx := context.Background()
	f := newBuiltinTurnFixture(t, fakeWorkflowLLM{})
	selection := TurnSelection{Agent: "codex", Model: "opus", Effort: "high"}
	_, _, err := f.svc.CreateUserActivityWithSelection(ctx, f.task.ID, "干活", CommentWorkflowChoiceDisabled, nil, selection)
	if err != nil {
		t.Fatalf("CreateUserActivityWithSelection: %v", err)
	}
	f.exec.waitExecuted(t)
	run := f.runflow(t)
	params := run.Graph.Nodes[0].Params
	for key, want := range map[string]string{"agent": "codex", "model": "opus", "effort": "high"} {
		if got, _ := params[key].(string); got != want {
			t.Fatalf("node param %s = %q, want %q", key, got, want)
		}
	}
	if got, _ := params["prompt"].(string); got != "干活" {
		t.Fatalf("node prompt = %q, want the user message body", got)
	}
}

func TestEmptyCatalogFallsBackToBuiltInRunflow(t *testing.T) {
	ctx := context.Background()
	f := newBuiltinTurnFixture(t, fakeWorkflowLLM{})
	_, _, err := f.svc.CreateUserActivity(ctx, f.task.ID, "随便聊聊", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	f.exec.waitExecuted(t)
	if f.direct.count() != 0 {
		t.Fatalf("direct executor invoked %d times, want 0", f.direct.count())
	}
	run := f.runflow(t)
	if run.WorkflowID != WorkflowBuiltInID {
		t.Fatalf("run workflow_id = %q, want %q", run.WorkflowID, WorkflowBuiltInID)
	}
}

func TestRecommendationFailureFallsBackToBuiltInRunflow(t *testing.T) {
	ctx := context.Background()
	f := newBuiltinTurnFixture(t, fakeWorkflowLLM{err: errors.New("llm down")})
	saved, err := f.workflows.SaveWorkflow(ctx, "", "", "demo", "tester", wfDef(wfNode("agent-1", NodeKindAgent)))
	must(t, err, "SaveWorkflow")
	must(t, f.workflows.UpdateMeta(ctx, saved.ID, &WorkflowMeta{AutoSelectEnabled: true}), "UpdateMeta")
	_, _, err = f.svc.CreateUserActivity(ctx, f.task.ID, "随便聊聊", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	f.exec.waitExecuted(t)
	if f.direct.count() != 0 {
		t.Fatalf("direct executor invoked %d times, want 0", f.direct.count())
	}
	run := f.runflow(t)
	if run.WorkflowID != WorkflowBuiltInID {
		t.Fatalf("run workflow_id = %q, want %q", run.WorkflowID, WorkflowBuiltInID)
	}
}

func TestRouteMessageAgentRunsBuiltInWorkflowWithBrief(t *testing.T) {
	ctx := context.Background()
	f := newBuiltinTurnFixture(t, fakeWorkflowLLM{})
	decision := RouterDecision{ID: "dec-builtin", TaskID: f.task.ID, RootID: f.root.ID, TriggerKind: RouterTriggerUserMessage}
	userAct := &TaskActivity{
		ID: "act-user-builtin", TaskID: f.task.ID, RootID: f.root.ID,
		Type: ActivityTypeUserMessage, Body: "原始消息", Status: ActivityStatusCompleted,
		PayloadJSON: `{"agent":"claude","model":"sonnet","effort":"medium"}`,
	}
	action := RouterAction{
		Kind: RouterActionMessageAgent, Seq: 1,
		Body: "改写后的简报：修复登录页表单校验",
	}
	if err := f.svc.applyRouteMessageAgent(ctx, &decision, f.task, userAct, &routeApplyState{}, action); err != nil {
		t.Fatalf("applyRouteMessageAgent: %v", err)
	}
	f.exec.waitExecuted(t)
	if f.direct.count() != 0 {
		t.Fatalf("direct executor invoked %d times, want 0", f.direct.count())
	}
	run := f.runflow(t)
	if run.WorkflowID != WorkflowBuiltInID {
		t.Fatalf("run workflow_id = %q, want %q", run.WorkflowID, WorkflowBuiltInID)
	}
	params := run.Graph.Nodes[0].Params
	if got, _ := params["prompt"].(string); got != action.Body {
		t.Fatalf("node prompt = %q, want the router brief", got)
	}
	if got, _ := params["model"].(string); got != "sonnet" {
		t.Fatalf("node model = %q, want sonnet", got)
	}
	// 重放同一决策不得再建 Run。
	if err := f.svc.applyRouteMessageAgent(ctx, &decision, f.task, userAct, &routeApplyState{}, action); err != nil {
		t.Fatalf("replay applyRouteMessageAgent: %v", err)
	}
	again := f.runflow(t)
	if again.ID != run.ID {
		t.Fatalf("replay created run %q, want the original %q", again.ID, run.ID)
	}
}

func TestBuiltInTurnFailsWhenExecutorNotConfigured(t *testing.T) {
	ctx := context.Background()
	f := newBuiltinTurnFixture(t, fakeWorkflowLLM{})
	f.svc.SetWorkflowExecutor(nil)
	_, agentAct, err := f.svc.CreateUserActivity(ctx, f.task.ID, "帮我改登录页", CommentWorkflowChoiceDisabled, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	if f.direct.count() != 0 {
		t.Fatalf("direct executor invoked %d times, want 0 (never fall back to direct)", f.direct.count())
	}
	if agentAct.Status != ActivityStatusFailed {
		t.Fatalf("agent activity status = %q, want failed", agentAct.Status)
	}
	if !strings.Contains(agentAct.Summary, "executor") {
		t.Fatalf("agent activity summary = %q, want an executor diagnosis", agentAct.Summary)
	}
	if _, err := f.store.WorkflowRunForTask(ctx, f.task.ID); !errors.Is(err, ErrWorkflowRunNotFound) {
		t.Fatalf("no runflow may be created without an executor, got %v", err)
	}
}

func TestBuiltInRunflowNodeRunsThroughNodeRunner(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("builtin-node-root", "builtin-node-root", t.TempDir())
	store, err := NewTaskStore(root)
	must(t, err, "NewTaskStore")
	t.Cleanup(func() { _ = store.Close() })
	task, err := store.CreateTask(ctx,
		Task{ID: "task-builtin-node", RootID: root.ID, Status: StatusPending, MainSessionKey: "sess-main"},
		TaskEvent{ID: "task-builtin-node-event", TaskID: "task-builtin-node", Type: "created"})
	must(t, err, "CreateTask")
	workflows := newWorkflowStore(t.TempDir())
	svc := NewActivityService(store, workflows, NewWorkflowRecommender(workflows, fakeWorkflowLLM{}))
	svc.SetWorkflowExecutor(&recordingWorkflowExecutor{done: make(chan struct{})})
	_, _, err = svc.CreateUserActivityWithSelection(ctx, task.ID, "干活", CommentWorkflowChoiceDisabled, nil,
		TurnSelection{Agent: "codex", Model: "opus", Effort: "high"})
	must(t, err, "CreateUserActivityWithSelection")
	run, err := store.WorkflowRunForTask(ctx, task.ID)
	must(t, err, "WorkflowRunForTask")
	node := run.Graph.Nodes[0]

	runtime := NewService(testRoots{root: root})
	runtime.SetWriterGate(NewWriterGate())
	runner := &scriptedWorkflowNodeRunner{}
	runtime.SetWorkflowNodeRunner(runner)
	nodeRun := NodeRun{ID: "nr-start-1", RunID: run.ID, NodeID: node.ID, LoopPath: "", Iteration: 1, Attempt: 1, Status: NodeRunQueued}
	if _, err := runtime.RunWorkflowNodeAttempt(ctx, store, run, node, nodeRun); err != nil {
		t.Fatalf("RunWorkflowNodeAttempt: %v", err)
	}
	if len(runner.execs) != 1 {
		t.Fatalf("node runner calls = %d, want 1", len(runner.execs))
	}
	exec := runner.execs[0]
	if exec.SessionPolicy != SessionReuseTaskMain {
		t.Fatalf("session policy = %q, want %q", exec.SessionPolicy, SessionReuseTaskMain)
	}
	if exec.Task.MainSessionKey != "sess-main" {
		t.Fatalf("exec task main session = %q, want sess-main", exec.Task.MainSessionKey)
	}
	if exec.Profile.Agent != "codex" || exec.Profile.Model != "opus" || exec.Profile.Effort != "high" {
		t.Fatalf("exec profile = %+v, want codex/opus/high", exec.Profile)
	}
	if exec.Prompt != "干活" {
		t.Fatalf("exec prompt = %q, want 干活", exec.Prompt)
	}
	reloaded, err := store.GetTask(ctx, task.ID)
	must(t, err, "GetTask")
	if reloaded.MainSessionKey != "sess-main" {
		t.Fatalf("main session key = %q after run, want sess-main untouched", reloaded.MainSessionKey)
	}
	if run.SessionKey != "" {
		t.Fatalf("run session key = %q, want empty (task_main does not bind a run session)", run.SessionKey)
	}
}

func TestBuiltInWorkflowStaysOutOfUserCatalog(t *testing.T) {
	ctx := context.Background()
	f := newBuiltinTurnFixture(t, fakeWorkflowLLM{})
	_, _, err := f.svc.CreateUserActivity(ctx, f.task.ID, "帮我改登录页", CommentWorkflowChoiceDisabled, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	f.exec.waitExecuted(t)
	list, err := f.workflows.ListAvailable(ctx)
	must(t, err, "ListAvailable")
	for _, wf := range list {
		if wf.ID == WorkflowBuiltInID {
			t.Fatal("built-in workflow must not appear in the user catalog")
		}
	}
	if _, err := f.workflows.SaveWorkflow(ctx, WorkflowBuiltInID, "r1", "覆盖内置", "attacker", wfDef(wfNode("x", NodeKindAgent))); err == nil {
		t.Fatal("SaveWorkflow must not accept the reserved built-in id")
	}
}
