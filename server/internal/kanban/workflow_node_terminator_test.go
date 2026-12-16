package kanban

import (
	"context"
	"testing"
)

// ── #22 根因：取消只打断回合、不收进程 ───────────────────────────────────────
//
// 生产现场（pc-wsl task 22）：同一节点 4 次 attempt 被取消 / 挂 waiting_user，
// 4 个 claude 进程全部还活着，PPID 都是 mindfs 本体。interruptWorkflowNodeRuns
// 只调 CancelSessionTurn，进程不退出，下一轮 driver 看到还有活会话就再拉一个
// attempt，越拉越多。
//
// 这条测试钉住收尾时的收进程范围：只收 per_node 专开的会话，任务主会话与 Run
// 共享会话必须留着 —— 取消一轮 Run 不该销毁用户的对话主线。

type recordingTerminator struct {
	terminated []string
	err        error
}

func (r *recordingTerminator) TerminateWorkflowNode(_ context.Context, nodeRun NodeRun) error {
	r.terminated = append(r.terminated, nodeRun.SessionKey)
	return r.err
}

func newTerminateFixture(t *testing.T) (*TaskStore, *Service, *WorkflowRun, string) {
	t.Helper()
	graph := WorkflowDefinition{Nodes: []WorkflowNode{
		{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现"}},
		{ID: "review", Kind: NodeKindAgent, Params: map[string]any{"prompt": "评审"}},
		{ID: "ship", Kind: NodeKindAgent, Params: map[string]any{"prompt": "发布"}},
	}}
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-term-task", "wf-term-run", graph)
	ctx := context.Background()

	if _, err := store.db.ExecContext(ctx, `UPDATE tasks SET main_session_key=? WHERE id=?`, "sess-main", run.TaskID); err != nil {
		t.Fatalf("set main_session_key: %v", err)
	}
	run.SessionKey = "sess-run"
	if _, err := store.db.ExecContext(ctx, `UPDATE workflow_runs SET session_key=? WHERE id=?`, "sess-run", run.ID); err != nil {
		t.Fatalf("set run shared session: %v", err)
	}
	return store, svc, run, root.ID
}

func TestCancelRunTerminatesPerNodeSessionsButKeepsMainAndShared(t *testing.T) {
	ctx := context.Background()
	store, svc, run, rootID := newTerminateFixture(t)

	startWorkflowAgentNode(t, store, run.ID, "build", "sess-node-a")
	startWorkflowAgentNode(t, store, run.ID, "review", "sess-node-b")
	// 一条绑在任务主会话上的行：取消整轮 Run 不能收掉它。
	startWorkflowAgentNode(t, store, run.ID, "ship", "sess-main")

	rec := &recordingTerminator{}
	svc.SetWorkflowNodeTerminatorForRoot(rootID, rec)

	if err := svc.cancelOpenWorkflowNodeRuns(ctx, rootID, store, run.ID, "operator"); err != nil {
		t.Fatalf("cancelOpenWorkflowNodeRuns: %v", err)
	}

	terminated := map[string]bool{}
	for _, k := range rec.terminated {
		terminated[k] = true
	}
	for _, want := range []string{"sess-node-a", "sess-node-b"} {
		if !terminated[want] {
			t.Errorf("per-node session %q was not terminated; got %v", want, rec.terminated)
		}
	}
	for _, keep := range []string{"sess-main", "sess-run"} {
		if terminated[keep] {
			t.Errorf("session %q must survive run cancellation; terminated=%v", keep, rec.terminated)
		}
	}
}

// 没有终止端口时保持旧行为：取消照常落库，不报错。
func TestCancelRunWithoutTerminatorStillCancels(t *testing.T) {
	ctx := context.Background()
	store, svc, run, rootID := newTerminateFixture(t)
	startWorkflowAgentNode(t, store, run.ID, "build", "sess-node-a")

	if err := svc.cancelOpenWorkflowNodeRuns(ctx, rootID, store, run.ID, "operator"); err != nil {
		t.Fatalf("cancelOpenWorkflowNodeRuns: %v", err)
	}
	nr, err := store.WorkflowNodeRunByID(ctx, workflowNodeRunID(run.ID, "build", "", 0, 1))
	if err != nil {
		t.Fatalf("WorkflowNodeRunByID: %v", err)
	}
	if nr.Status != NodeRunCancelled {
		t.Errorf("status = %q, want cancelled", nr.Status)
	}
}

// 终止失败不回改已落库的终态：取消是操作员的决定，收进程失败只该记日志。
func TestTerminateFailureDoesNotRewriteCancelledState(t *testing.T) {
	ctx := context.Background()
	store, svc, run, rootID := newTerminateFixture(t)
	startWorkflowAgentNode(t, store, run.ID, "build", "sess-node-a")

	svc.SetWorkflowNodeTerminatorForRoot(rootID, &recordingTerminator{err: errTerminateBoom{}})

	if err := svc.cancelOpenWorkflowNodeRuns(ctx, rootID, store, run.ID, "operator"); err != nil {
		t.Fatalf("cancelOpenWorkflowNodeRuns must not fail on terminate error: %v", err)
	}
	nr, err := store.WorkflowNodeRunByID(ctx, workflowNodeRunID(run.ID, "build", "", 0, 1))
	if err != nil {
		t.Fatalf("WorkflowNodeRunByID: %v", err)
	}
	if nr.Status != NodeRunCancelled {
		t.Errorf("status = %q, want cancelled even though terminate failed", nr.Status)
	}
}

type errTerminateBoom struct{}

func (errTerminateBoom) Error() string { return "terminate boom" }

// router_cancel_node 是 Router 停 worker 的入口，它**不走** cancelOpenWorkflowNodeRuns
// （直接 interrupt + cancelWorkflowNodeRunProjected）。不在这条路径上接 terminator，
// Router 就还是「停了但没停掉」——#22 现场里那一档正是它。
func TestRouterCancelNodeTerminatesSession(t *testing.T) {
	ctx := context.Background()
	graph := WorkflowDefinition{Nodes: []WorkflowNode{
		{ID: "execute", Kind: NodeKindAgent, Params: map[string]any{"prompt": "改代码"}},
	}}
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-term-router", "wf-term-router-run", graph)
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "sess-execute")

	rec := &recordingTerminator{}
	svc.SetWorkflowNodeTerminatorForRoot(root.ID, rec)

	if err := svc.CancelWorkflowNodeForRouter(ctx, root.ID, run.TaskID, nr.ID, "router_cancel_node"); err != nil {
		t.Fatalf("CancelWorkflowNodeForRouter: %v", err)
	}
	if len(rec.terminated) != 1 || rec.terminated[0] != "sess-execute" {
		t.Fatalf("terminated = %v, want exactly [sess-execute]", rec.terminated)
	}
}

// 任务主会话上的节点被 router 取消时同样不收进程：收掉会销毁用户的对话主线。
func TestRouterCancelNodeKeepsTaskMainSession(t *testing.T) {
	ctx := context.Background()
	graph := WorkflowDefinition{Nodes: []WorkflowNode{
		{ID: "execute", Kind: NodeKindAgent, Params: map[string]any{"prompt": "改代码"}},
	}}
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-term-router-main", "wf-term-router-main-run", graph)
	if _, err := store.db.ExecContext(ctx, `UPDATE tasks SET main_session_key=? WHERE id=?`, "sess-main", run.TaskID); err != nil {
		t.Fatalf("set main_session_key: %v", err)
	}
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "sess-main")

	rec := &recordingTerminator{}
	svc.SetWorkflowNodeTerminatorForRoot(root.ID, rec)

	if err := svc.CancelWorkflowNodeForRouter(ctx, root.ID, run.TaskID, nr.ID, "router_cancel_node"); err != nil {
		t.Fatalf("CancelWorkflowNodeForRouter: %v", err)
	}
	if len(rec.terminated) != 0 {
		t.Fatalf("task main session must survive; terminated=%v", rec.terminated)
	}
}
