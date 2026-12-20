package kanban

import (
	"context"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// runflows.session_key 是「一轮 Run 一条会话」的存储层：能写、能读回，而且
// 先到先得 —— 并行分支同时起步时只有一条会话能成为 Run 的会话。节点侧已经不再
// 由 prepare 回写它（plan §8.1），但投递锁与历史 Run 仍读这个键。
func TestRunflowSessionKeyFirstWriterWins(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("run-session-root", "run-session-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	defer store.Close()
	if _, err := store.CreateTask(ctx, Task{ID: "run-session-task", RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: "run-session-event", TaskID: "run-session-task", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	run := &Runflow{ID: "run-session-1", TaskID: "run-session-task", Revision: 1,
		Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "n", Kind: NodeKindAgent}}}}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	if key, err := store.RunflowSessionKey(ctx, run.ID); err != nil || key != "" {
		t.Fatalf("fresh run session = %q err=%v, want empty", key, err)
	}

	winner, err := store.SetRunflowSessionKey(ctx, run.ID, "sess-a")
	if err != nil || winner != "sess-a" {
		t.Fatalf("first bind = %q err=%v, want sess-a", winner, err)
	}
	// 落败的写入不能覆盖已经生效的会话，返回的必须是库里那一条。
	loser, err := store.SetRunflowSessionKey(ctx, run.ID, "sess-b")
	if err != nil || loser != "sess-a" {
		t.Fatalf("second bind = %q err=%v, want sess-a (first writer wins)", loser, err)
	}
	got, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	if got.SessionKey != "sess-a" {
		t.Fatalf("run session_key = %q, want sess-a", got.SessionKey)
	}
	// 绑定会话不是运行状态：不能推进 revision，否则正在跑的 driver 会撞 CAS。
	if got.Revision != 1 {
		t.Fatalf("revision = %d, want 1 (session binding must not bump CAS)", got.Revision)
	}
}

// Router 的 session_mode=continue 依赖「任务最近实际在用的会话」：活动优先，
// 其次上一轮 Run 的共享会话，最后才是任务主会话。
func TestLatestTaskSessionKeyOrder(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("latest-session-root", "latest-session-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	defer store.Close()
	if _, err := store.CreateTask(ctx, Task{ID: "latest-task", RootID: root.ID, Status: StatusPending, MainSessionKey: "sess-main"},
		TaskEvent{ID: "latest-event", TaskID: "latest-task", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if key, err := store.LatestTaskSessionKey(ctx, "latest-task"); err != nil || key != "sess-main" {
		t.Fatalf("main fallback = %q err=%v, want sess-main", key, err)
	}

	run := &Runflow{ID: "latest-run", TaskID: "latest-task", Revision: 1, SessionKey: "sess-run",
		Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "n", Kind: NodeKindAgent}}}}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	if key, err := store.LatestTaskSessionKey(ctx, "latest-task"); err != nil || key != "sess-run" {
		t.Fatalf("run fallback = %q err=%v, want sess-run", key, err)
	}

	activities := NewActivityStore(store.db)
	older := &TaskActivity{ID: "latest-act-1", TaskID: "latest-task", RootID: root.ID, Type: ActivityTypeUserMessage,
		Role: RoleUser, Body: "旧留言", SessionKey: "sess-older", CreatedAt: time.Now().UTC().Add(-time.Hour)}
	if err := activities.Insert(ctx, older); err != nil {
		t.Fatalf("insert older activity: %v", err)
	}
	if key, err := store.LatestTaskSessionKey(ctx, "latest-task"); err != nil || key != "sess-older" {
		t.Fatalf("activity fallback = %q err=%v, want sess-older", key, err)
	}
	newer := &TaskActivity{ID: "latest-act-2", TaskID: "latest-task", RootID: root.ID, Type: ActivityTypeUserMessage,
		Role: RoleUser, Body: "新留言", SessionKey: "sess-newer", CreatedAt: time.Now().UTC()}
	if err := activities.Insert(ctx, newer); err != nil {
		t.Fatalf("insert newer activity: %v", err)
	}
	if key, err := store.LatestTaskSessionKey(ctx, "latest-task"); err != nil || key != "sess-newer" {
		t.Fatalf("latest activity = %q err=%v, want sess-newer", key, err)
	}
}

// 任务归档的级联必须能看见 Run 的共享会话：它只记在 runflows.session_key
// 上，节点行反查不到（2026-11-20 起的默认策略）。漏收会让归档后它继续留在侧栏。
func TestTaskRelatedSessionKeysIncludesRunSession(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("archive-run-session-root", "archive-run-session-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	defer store.Close()
	if _, err := store.CreateTask(ctx, Task{ID: "archive-run-task", RootID: root.ID, Status: StatusSuccess, MainSessionKey: "sess-main"},
		TaskEvent{ID: "archive-run-event", TaskID: "archive-run-task", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	run := &Runflow{ID: "archive-run", TaskID: "archive-run-task", Revision: 1, SessionKey: "sess-run",
		Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "n", Kind: NodeKindAgent}}}}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	keys, err := store.TaskRelatedSessionKeys(ctx, "archive-run-task")
	if err != nil {
		t.Fatalf("TaskRelatedSessionKeys: %v", err)
	}
	found := map[string]bool{}
	for _, key := range keys {
		found[key] = true
	}
	if !found["sess-main"] || !found["sess-run"] {
		t.Fatalf("related keys = %v, want sess-main and sess-run", keys)
	}
}

// 多节点共享一条会话不再是策略（plan §8.1 只保留 new_session / specified_session），
// 而是几个节点各自 specified_session 到同一个 key。prepare 不再往
// runflows.session_key 回写「第一个节点建的会话」。
type recordingSessionRunner struct {
	seen []WorkflowNodeExecution
}

func (r *recordingSessionRunner) EnsureWorkflowNodeSession(_ context.Context, exec WorkflowNodeExecution) (string, error) {
	r.seen = append(r.seen, exec)
	// 已经绑定过的会话就是当前会话：继续、重试、恢复都用它（plan §8.2）。
	if key := strings.TrimSpace(exec.RunflowNode.SessionKey); key != "" {
		return key, nil
	}
	if exec.SessionStrategy == SessionStrategySpecified && exec.SpecifiedSessionKey != "" {
		return exec.SpecifiedSessionKey, nil
	}
	return "sess-" + exec.Node.ID, nil
}

func (r *recordingSessionRunner) RunWorkflowNode(_ context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
	return WorkflowNodeResult{Outcome: WorkflowNodeDone, SessionKey: exec.RunflowNode.SessionKey}, nil
}

func TestPrepareWorkflowNodeSharesSessionViaSpecifiedStrategy(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("share-session-root", "share-session-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	defer store.Close()
	if _, err := store.CreateTask(ctx, Task{ID: "share-task", RootID: root.ID, Status: StatusPending, Name: "共享会话"},
		TaskEvent{ID: "share-event", TaskID: "share-task", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	graph := WorkflowDefinition{Nodes: []WorkflowNode{
		{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现", "session_strategy": SessionStrategySpecified, "specified_session_key": "sess-shared"}},
		{ID: "review", Kind: NodeKindAgent, Params: map[string]any{"prompt": "审查", "session_strategy": SessionStrategySpecified, "specified_session_key": "sess-shared"}},
		{ID: "probe", Kind: NodeKindAgent, Params: map[string]any{"prompt": "探针", "session_strategy": SessionStrategyNew}},
	}}
	run := &Runflow{ID: "share-run", TaskID: "share-task", Revision: 1, Graph: graph}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	runner := &recordingSessionRunner{}
	svc := NewService(nil)
	svc.SetWorkflowNodeRunner(runner)

	first, err := svc.PrepareWorkflowNode(ctx, store, run, graph.Nodes[0], RunflowNode{ID: "nr-1", RunID: run.ID, NodeID: "build", Attempt: 1})
	if err != nil {
		t.Fatalf("prepare build: %v", err)
	}
	if first.RunflowNode.SessionKey != "sess-shared" {
		t.Fatalf("build session = %q, want sess-shared", first.RunflowNode.SessionKey)
	}
	second, err := svc.PrepareWorkflowNode(ctx, store, run, graph.Nodes[1], RunflowNode{ID: "nr-2", RunID: run.ID, NodeID: "review", Attempt: 1})
	if err != nil {
		t.Fatalf("prepare review: %v", err)
	}
	if second.RunflowNode.SessionKey != "sess-shared" {
		t.Fatalf("review session = %q, want the shared sess-shared", second.RunflowNode.SessionKey)
	}
	if len(runner.seen) != 2 || runner.seen[1].SpecifiedSessionKey != "sess-shared" {
		t.Fatalf("runner did not receive the specified session: %#v", runner.seen)
	}
	// 共享是节点各自指名同一条会话的结果，Run 自己不再记会话。
	if key, err := store.RunflowSessionKey(ctx, run.ID); err != nil || key != "" {
		t.Fatalf("run session = %q err=%v, want empty (prepare no longer binds a run session)", key, err)
	}

	// new_session：显式另起一段对话，不受别人的指名会话影响。
	third, err := svc.PrepareWorkflowNode(ctx, store, run, graph.Nodes[2], RunflowNode{ID: "nr-3", RunID: run.ID, NodeID: "probe", Attempt: 1})
	if err != nil {
		t.Fatalf("prepare probe: %v", err)
	}
	if third.RunflowNode.SessionKey != "sess-probe" {
		t.Fatalf("probe session = %q, want sess-probe", third.RunflowNode.SessionKey)
	}
	if key, _ := store.RunflowSessionKey(ctx, run.ID); key != "" {
		t.Fatalf("new_session overwrote run session: %q", key)
	}
}

// 内置单节点 Workflow（普通留言）并进任务主会话：执行期解析成显式
// specified_session，节点已经绑过会话时不再抢答（§8.2）。
func TestBuiltinNodeJoinsTaskMainSession(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("builtin-main-session-root", "builtin-main-session-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	defer store.Close()
	if _, err := store.CreateTask(ctx, Task{ID: "builtin-main-task", RootID: root.ID, Status: StatusPending, MainSessionKey: "sess-main"},
		TaskEvent{ID: "builtin-main-event", TaskID: "builtin-main-task", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	// 内置 Run 的 WorkflowID 是关键；图里换成普通 prompt，免得测试要先造一轮留言。
	run := &Runflow{ID: "builtin-run", TaskID: "builtin-main-task", Revision: 1,
		WorkflowID: WorkflowBuiltInID,
		Graph:      WorkflowDefinition{Nodes: []WorkflowNode{{ID: "start", Kind: NodeKindAgent, Params: map[string]any{"prompt": "继续"}}}}}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	runner := &recordingSessionRunner{}
	svc := NewService(nil)
	svc.SetWorkflowNodeRunner(runner)

	node := run.Graph.Nodes[0]
	exec, err := svc.PrepareWorkflowNode(ctx, store, run, node, RunflowNode{ID: "nr-builtin", RunID: run.ID, NodeID: node.ID, Attempt: 1})
	if err != nil {
		t.Fatalf("prepare builtin node: %v", err)
	}
	if exec.SessionStrategy != SessionStrategySpecified || exec.SpecifiedSessionKey != "sess-main" || !exec.SpecifiedSessionOptional {
		t.Fatalf("builtin exec = %q/%q optional=%v, want specified_session/sess-main optional=true",
			exec.SessionStrategy, exec.SpecifiedSessionKey, exec.SpecifiedSessionOptional)
	}
	if exec.RunflowNode.SessionKey != "sess-main" {
		t.Fatalf("builtin session = %q, want the task main session", exec.RunflowNode.SessionKey)
	}

	// 已经绑定过的节点沿用当前会话，主会话不抢答（§8.2）。
	bound, err := svc.PrepareWorkflowNode(ctx, store, run, node,
		RunflowNode{ID: "nr-builtin-2", RunID: run.ID, NodeID: node.ID, Attempt: 2, SessionKey: "sess-own"})
	if err != nil {
		t.Fatalf("prepare bound builtin node: %v", err)
	}
	if bound.RunflowNode.SessionKey != "sess-own" {
		t.Fatalf("bound builtin session = %q, want sess-own", bound.RunflowNode.SessionKey)
	}
}
