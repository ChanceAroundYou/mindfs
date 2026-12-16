package kanban

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// markWorkflowWorkspaceWrote 模拟节点已经把副作用写进工作树：只有出现这种证据，
// 重启对账才必须停在 unknown，而不是按「无写入」自动重排。
func markWorkflowWorkspaceWrote(t *testing.T, root fs.RootInfo, nr NodeRun) {
	t.Helper()
	path := filepath.Join(root.RootPath, "agent-side-effect.txt")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatalf("write workspace evidence: %v", err)
	}
	// 文件系统 mtime 精度可能截断到秒，显式推到 StartedAt 之后。
	stamp := nr.StartedAt.Add(time.Minute)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatalf("stamp workspace evidence: %v", err)
	}
}

// 显式发起的 Run（triggered_by=user、没有 router_decision_id）不属于 Router
// 的正常生命周期，扫描时应当跳过；但启动对账把在跑节点标成 unknown 是用户必须
// 知道的事实，不能被同一个 ownership 闸门静默吞掉。#112 现场就是这样：Run 被
// 重启打断，Router 一条事件都没收到。
func TestStartupReconcileEmitsForExplicitRun(t *testing.T) {
	ctx := context.Background()
	taskID, runID := "task-explicit-recovery", "run-explicit-recovery"
	store, svc, run, root := newWorkflowCommentFixture(t, taskID, runID, WorkflowDefinition{
		Nodes: []WorkflowNode{{ID: "plan", Kind: NodeKindAgent, Params: map[string]any{"prompt": "规划"}}},
	})
	if _, err := store.db.ExecContext(ctx,
		`UPDATE workflow_runs SET triggered_by = ? WHERE id = ?`, WorkflowTriggeredByUser, run.ID); err != nil {
		t.Fatalf("set triggered_by: %v", err)
	}
	userAct := &TaskActivity{
		ID: "act-explicit-user", TaskID: taskID, RootID: root.ID, Type: ActivityTypeUserMessage,
		Role: RoleUser, Body: "把这件事做完", CreatedAt: time.Now().UTC().Add(-time.Minute),
	}
	if err := NewActivityStore(store.db).Insert(ctx, userAct); err != nil {
		t.Fatalf("insert user activity: %v", err)
	}
	startWorkflowAgentNode(t, store, run.ID, "plan", "sess-explicit")

	if _, err := svc.RecoverOnStartupForRoot(ctx, root.ID, nil); err != nil {
		t.Fatalf("RecoverOnStartupForRoot: %v", err)
	}
	events, err := svc.ListRouterEventsForTask(ctx, root.ID, taskID)
	if err != nil {
		t.Fatalf("ListRouterEventsForTask: %v", err)
	}
	var startup *RouterEvent
	for i := range events {
		if events[i].Kind == RouterEventStartupReconcile && events[i].RunID == run.ID {
			startup = &events[i]
			break
		}
	}
	if startup == nil {
		t.Fatalf("显式 Run 的启动对账事件被吞了：%+v", events)
	}
	if startup.UserActivityID != userAct.ID {
		t.Fatalf("startup event user activity = %q, want %q", startup.UserActivityID, userAct.ID)
	}
}

// 启动对账把 NodeRun 标成 unknown 时，NodeStates 从来没被写过（投影只在节点
// 终态时写）。#86 因此同时坏了三件事：
//  1. 时间线 0 个节点（空投影）；
//  2. 挂在这一轮上的回复活动永远 running（转圈不停）；
//  3. Router 被空投影判成「有活动执行」，永久拒绝新回合。
//
// 恢复路径必须把这半写状态补齐：投影写 unknown、回复活动结算掉。
func TestStartupRecoveryUnknownWritesProjectionAndSettlesReply(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-ghost", "run-ghost", WorkflowDefinition{
		Nodes: []WorkflowNode{{ID: "execute", Kind: NodeKindAgent, Params: map[string]any{"prompt": "归档会话"}}},
	})
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "sess-execute")
	markWorkflowWorkspaceWrote(t, root, nr)
	acts := NewActivityStore(store.db)
	if err := acts.Insert(ctx, &TaskActivity{
		ID: "act-ghost", TaskID: "task-ghost", RootID: root.ID, Type: ActivityTypeAgentReply,
		Role: RoleAgent, Status: ActivityStatusRunning, RunID: run.ID, Body: "步骤 1/1: 归档",
	}); err != nil {
		t.Fatalf("Insert activity: %v", err)
	}

	plan, err := svc.RecoverOnStartupForRoot(ctx, root.ID, fakeSessionProbe{found: true, resumable: false})
	if err != nil {
		t.Fatalf("RecoverOnStartupForRoot: %v", err)
	}
	if len(plan.UnknownIDs) != 1 || plan.UnknownIDs[0] != nr.ID {
		t.Fatalf("unknown ids = %v, want [%s]", plan.UnknownIDs, nr.ID)
	}

	reloaded, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID: %v", err)
	}
	if got := reloaded.NodeStates["execute"]; got != NodeRunUnknown {
		t.Fatalf("node projection = %q, want %q（否则时间线永远是 0 个节点）", got, NodeRunUnknown)
	}

	activity, err := acts.Get(ctx, "act-ghost")
	if err != nil {
		t.Fatalf("Get activity: %v", err)
	}
	if activity.Status != ActivityStatusCancelled {
		t.Fatalf("回复活动状态 = %q, want cancelled（否则一直转圈）", activity.Status)
	}
	if activity.Summary == "" {
		t.Fatal("结算必须留一句可读说明")
	}
	if activity.Body != "" {
		t.Fatalf("进度正文要清空，got %q", activity.Body)
	}
}

// unknown 补齐之后，Router 看到的 brief 必须已经放行新回合 —— 两半修复要合得上。
func TestStartupRecoveryUnknownUnblocksRouterTurn(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-ghost", "run-ghost", WorkflowDefinition{
		Nodes: []WorkflowNode{{ID: "execute", Kind: NodeKindAgent, Params: map[string]any{"prompt": "归档会话"}}},
	})
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "sess-execute")
	markWorkflowWorkspaceWrote(t, root, nr)
	if _, err := svc.RecoverOnStartupForRoot(ctx, root.ID, fakeSessionProbe{found: true, resumable: false}); err != nil {
		t.Fatalf("RecoverOnStartupForRoot: %v", err)
	}
	task, err := store.GetTask(ctx, "task-ghost")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusWaitingUser {
		t.Fatalf("task status = %q, want waiting_user", task.Status)
	}
	brief := briefFor(t, store, task.ID)
	if brief.ActiveExecution != nil {
		t.Fatalf("恢复后不能再挂活动执行：%+v", brief.ActiveExecution)
	}
	if err := runWorkflowActionError(brief); err != nil {
		t.Fatalf("恢复后必须放行新一轮，got %v", err)
	}
}

// 还有节点被重排时（wake），这一轮会继续跑：不能把回复结算掉。
func TestStartupRecoveryRequeueKeepsReplyRunning(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-requeue", "run-requeue", WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "execute", Kind: NodeKindAgent, Params: map[string]any{"prompt": "归档会话"}},
			{ID: "verify", Kind: NodeKindAgent, Params: map[string]any{"prompt": "复核"}},
		},
		Edges: []WorkflowEdge{{From: "execute", To: "verify"}},
	})
	// execute 已经跑完，verify 只是排了队（还没发出去）：重启后重排，这一轮继续。
	commitTestNodeStatus(t, store, run.ID, "execute", NodeRunSuccess)
	queued := NodeRun{ID: workflowNodeRunID(run.ID, "verify", "", 0, 1), RunID: run.ID, NodeID: "verify", Attempt: 1, Status: NodeRunQueued}
	if _, won, err := store.ClaimWorkflowNodeRun(ctx, queued); err != nil || !won {
		t.Fatalf("ClaimWorkflowNodeRun(verify) won=%v err=%v", won, err)
	}
	acts := NewActivityStore(store.db)
	if err := acts.Insert(ctx, &TaskActivity{
		ID: "act-requeue", TaskID: "task-requeue", RootID: root.ID, Type: ActivityTypeAgentReply,
		Role: RoleAgent, Status: ActivityStatusRunning, RunID: run.ID,
	}); err != nil {
		t.Fatalf("Insert activity: %v", err)
	}

	if _, err := svc.RecoverOnStartupForRoot(ctx, root.ID, fakeSessionProbe{found: true, resumable: false}); err != nil {
		t.Fatalf("RecoverOnStartupForRoot: %v", err)
	}
	activity, err := acts.Get(ctx, "act-requeue")
	if err != nil {
		t.Fatalf("Get activity: %v", err)
	}
	if activity.Status != ActivityStatusRunning {
		t.Fatalf("这一轮还会继续跑，回复不能被结算，got %q", activity.Status)
	}
}

// 已被启动对账标成 unknown 的节点不能被自动扫描重放：重启后唯一允许的动作是
// 按持久化退避做只读核查（事件表/回复/工作区证据），间隔逐步拉长，重启不重置。
func TestRecoveredUnknownNodeRecheckBacksOffWithoutReplay(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-probe-unknown", "run-probe-unknown", WorkflowDefinition{
		Nodes: []WorkflowNode{{ID: "execute", Kind: NodeKindAgent, Params: map[string]any{"prompt": "归档会话"}}},
	})
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "sess-probe-unknown")
	markWorkflowWorkspaceWrote(t, root, nr)
	if _, err := svc.RecoverOnStartupForRoot(ctx, root.ID, fakeSessionProbe{found: true, resumable: false}); err != nil {
		t.Fatalf("RecoverOnStartupForRoot: %v", err)
	}
	fresh, err := store.WorkflowNodeRunByID(ctx, nr.ID)
	if err != nil {
		t.Fatalf("WorkflowNodeRunByID: %v", err)
	}
	if fresh.Status != NodeRunUnknown {
		t.Fatalf("node run status = %q, want unknown", fresh.Status)
	}

	now := time.Now().UTC().Truncate(time.Second)
	probeKey := routerProbeKeyUnknownNode(nr.ID)
	attempts := func(s *TaskStore) int {
		t.Helper()
		st, _, err := NewRouterStore(s.db).routerProbeDue(ctx, root.ID, probeKey, time.Time{})
		if err != nil {
			t.Fatalf("routerProbeDue: %v", err)
		}
		return st.Attempts
	}
	assertStillUnknown := func(s *TaskStore) {
		t.Helper()
		rows, err := s.ListWorkflowNodeRuns(ctx, run.ID)
		if err != nil {
			t.Fatalf("ListWorkflowNodeRuns: %v", err)
		}
		if len(rows) != 1 || rows[0].Status != NodeRunUnknown {
			t.Fatalf("自动核查不得重放/新增节点：%+v", rows)
		}
	}

	if err := svc.recheckRecoveredWorkflowRuns(ctx, root.ID, now); err != nil {
		t.Fatalf("recheck: %v", err)
	}
	if got := attempts(store); got != 1 {
		t.Fatalf("attempts after first recheck = %d, want 1", got)
	}
	assertStillUnknown(store)

	if err := svc.recheckRecoveredWorkflowRuns(ctx, root.ID, now.Add(time.Minute)); err != nil {
		t.Fatalf("recheck inside window: %v", err)
	}
	if got := attempts(store); got != 1 {
		t.Fatalf("attempts inside the first window = %d, want 1 (backoff)", got)
	}

	if err := svc.recheckRecoveredWorkflowRuns(ctx, root.ID, now.Add(6*time.Minute)); err != nil {
		t.Fatalf("recheck at next-check: %v", err)
	}
	if got := attempts(store); got != 2 {
		t.Fatalf("attempts after second window = %d, want 2", got)
	}
	assertStillUnknown(store)

	// 重启：退避来自库，新 Service 不能在窗口内重置并再核查一次。
	svc2 := NewService(testRoots{root: root})
	store2, err := svc2.taskStore(root.ID)
	if err != nil {
		t.Fatalf("restart task store: %v", err)
	}
	t.Cleanup(func() { _ = store2.Close() })
	if err := svc2.recheckRecoveredWorkflowRuns(ctx, root.ID, now.Add(7*time.Minute)); err != nil {
		t.Fatalf("recheck after restart: %v", err)
	}
	if got := attempts(store2); got != 2 {
		t.Fatalf("attempts after restart = %d, want 2 (backoff must persist)", got)
	}
	assertStillUnknown(store2)
}
