package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// #86 现场（2026-11-19 看板归档）：
//
//	90s 回合超时 → 旧路径新建 Run → 进程重启把唯一节点标成 unknown，但
//	node_states_json 只在节点终态时写，于是投影一直是空的。
//	runflowHasOpenNodes 把空投影当成「刚建的 Run」，ActiveExecution 永久挂着，
//	Router 只能反复说「我不能新开一轮」。
//
// 用户裁定：unknown 算已收尾（节点已经不在跑），但仍然要少出 unknown。
// 「已收尾」与 workflowNodeStateTerminal 是两套语义 —— 后者必须继续把 unknown
// 当非终态，否则被取代时不会冻结成 cancelled。

func newSettledGateFixture(t *testing.T) (*TaskStore, Task, *Runflow) {
	t.Helper()
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-settled", "run-settled", WorkflowDefinition{
		Nodes: []WorkflowNode{{ID: "execute", Kind: NodeKindAgent, Params: map[string]any{"prompt": "归档会话"}}},
	})
	// 重启对账把任务推到 waiting_user（unknown 要人看），这正是 #86 的形态。
	if err := store.UpdateTaskStatus(ctx, "task-settled", StatusPending, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}
	task, err := store.GetTask(ctx, "task-settled")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	return store, task, run
}

func markRecoveryPending(t *testing.T, store *TaskStore, nr RunflowNode) {
	t.Helper()
	changed, err := store.MarkRunflowNodeRecoveryPending(context.Background(), nr, "startup_ambiguous_side_effect")
	if err != nil {
		t.Fatalf("MarkRunflowNodeRecoveryPending: %v", err)
	}
	if !changed {
		t.Fatalf("node run %s was not transitioned to unknown", nr.ID)
	}
}

func runWorkflowActionError(brief *SituationBrief) error {
	brief.Workflows = []RouterBriefWorkflow{{ID: "wf-1", Name: "归档"}}
	return validateRouterActions(brief, []RouterAction{{
		Kind: RouterActionRunWorkflow, WorkflowID: "wf-1", SessionMode: RouterSessionModeNew,
	}}, RouterConfig{}.Normalized())
}

func TestSituationBriefUnknownRunflowNodeDoesNotBlockNewExecution(t *testing.T) {
	store, task, run := newSettledGateFixture(t)
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "sess-execute")
	markRecoveryPending(t, store, nr)

	brief := briefFor(t, store, task.ID)
	if brief.ActiveExecution != nil {
		t.Fatalf("unknown 节点已经不在跑，不能再挂活动执行：%+v", brief.ActiveExecution)
	}
	if err := runWorkflowActionError(brief); err != nil {
		t.Fatalf("unknown 节点必须放行新一轮执行，got %v", err)
	}
	if brief.LatestRun == nil || brief.LatestRun.NodeSummary["unknown"] != 1 {
		t.Fatalf("node_summary 要如实报 unknown，got %+v", brief.LatestRun)
	}
}

func TestSituationBriefUnknownProjectionDoesNotBlockNewExecution(t *testing.T) {
	ctx := context.Background()
	store, task, run := newSettledGateFixture(t)
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "sess-execute")
	markRecoveryPending(t, store, nr)
	// 恢复路径补写投影之后同样必须放行（两种形态都要成立）。
	loaded, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	loaded.NodeStates["execute"] = RunflowNodePending
	if err := store.SaveRunflowWithEvent(ctx, loaded, RunflowEvent{Type: WorkflowEventNodeUnknown}); err != nil {
		t.Fatalf("SaveRunflowWithEvent: %v", err)
	}

	brief := briefFor(t, store, task.ID)
	if brief.ActiveExecution != nil {
		t.Fatalf("unknown 投影也不能挂活动执行：%+v", brief.ActiveExecution)
	}
	if err := runWorkflowActionError(brief); err != nil {
		t.Fatalf("unknown 投影必须放行新一轮执行，got %v", err)
	}
}

func TestSituationBriefRunningRunflowNodeStillBlocksNewExecution(t *testing.T) {
	store, task, run := newSettledGateFixture(t)
	startWorkflowAgentNode(t, store, run.ID, "execute", "sess-execute")

	brief := briefFor(t, store, task.ID)
	if brief.ActiveExecution == nil {
		t.Fatal("running 节点必须仍然是活动执行")
	}
	err := runWorkflowActionError(brief)
	if err == nil || !strings.Contains(err.Error(), "execution is active") {
		t.Fatalf("running 节点必须挡住新一轮，got %v", err)
	}
}

// 投影说 fail、但同一行已就地重排回 queued（重试）：节点其实还会动，
// 不能读投影就判「已收尾」，否则 Router 会在重试在飞时再开一条执行。
func TestSituationBriefQueuedRetryOverridesSettledProjection(t *testing.T) {
	ctx := context.Background()
	store, task, run := newSettledGateFixture(t)
	commitTestNodeStatus(t, store, run.ID, "execute", RunflowNodeFail)
	// 唯一 Node 模型：重试就地重排同一行，不另开行。
	old, err := store.RunflowNodeByKey(ctx, run.ID, "execute", "", 0)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	if _, won, err := store.requeueNode(ctx, run, old, old, ""); err != nil || !won {
		t.Fatalf("requeueNode(retry) won=%v err=%v", won, err)
	}

	brief := briefFor(t, store, task.ID)
	if brief.ActiveExecution == nil {
		t.Fatal("排队的重试仍会让这个节点动起来，必须算活动执行")
	}
	if err := runWorkflowActionError(brief); err == nil {
		t.Fatal("重试在排队时必须挡住新一轮")
	}
}

// markMergeAmbiguousRunflowNode 造一条「独立 worktree 已绑定、续合并失败」的 unknown
// 行：output 里带 worktree_error，正是 resumeWorkflowNodeMergeAfterRestart 的落库形状。
func markMergeAmbiguousRunflowNode(t *testing.T, store *TaskStore, runID, nodeID string) RunflowNode {
	t.Helper()
	ctx := context.Background()
	nr := RunflowNode{
		ID: runflowNodeID(runID, nodeID, "", 0), RunID: runID, NodeID: nodeID,
		Status: RunflowNodePending, WorktreeID: "wt-" + nodeID, WorktreePath: "/tmp/wt-" + nodeID, WorktreeBranch: "task-merge",
	}
	claimed, won, err := store.ClaimRunflowNode(ctx, nr)
	if err != nil || !won {
		t.Fatalf("ClaimRunflowNode(merge) won=%v err=%v", won, err)
	}
	if err := store.BeginRunflowNode(ctx, claimed, time.Now().UTC()); err != nil {
		t.Fatalf("BeginRunflowNode(merge): %v", err)
	}
	if err := store.FinishRunflowNode(ctx, claimed, RunflowNodePending,
		map[string]any{"worktree_error": "merge conflict in kanban.go", "worktree": map[string]any{"merged": false}},
		time.Now().UTC(), WorkflowEventNodeUnknown, map[string]any{"reason": "merge conflict in kanban.go"}); err != nil {
		t.Fatalf("FinishRunflowNode(merge unknown): %v", err)
	}
	return claimed
}

// 用户裁定（2026-11-20）4：merge 来的 unknown 与重启来的 unknown 不是一回事。
// 前者分支可能只合了一半，主树状态未收敛；此时放行新一轮，新节点会在不明状态
// 的主树上继续写。它必须继续挡闸门。
func TestSituationBriefMergeUnknownRunflowNodeStillBlocksNewExecution(t *testing.T) {
	store, task, run := newSettledGateFixture(t)
	markMergeAmbiguousRunflowNode(t, store, run.ID, "execute")

	brief := briefFor(t, store, task.ID)
	if brief.ActiveExecution == nil {
		t.Fatal("worktree 未收敛的 unknown 必须仍然是活动执行")
	}
	err := runWorkflowActionError(brief)
	if err == nil || !strings.Contains(err.Error(), "execution is active") {
		t.Fatalf("合并不明的 unknown 必须挡住新一轮，got %v", err)
	}
}

// 挡住的条件只对未收敛的行成立：同节点就地重排并成功后，合并不明不能再把
// 闸门永远锁死。
func TestSituationBriefMergeUnknownSupersededByRetryAllowsNewExecution(t *testing.T) {
	ctx := context.Background()
	store, task, run := newSettledGateFixture(t)
	markMergeAmbiguousRunflowNode(t, store, run.ID, "execute")
	// 唯一 Node 模型：重试就地重排同一行，不另开行。旧结构还带着 queued，
	// 重排前先读回当前行。
	fresh, err := store.RunflowNodeByKey(ctx, run.ID, "execute", "", 0)
	if err != nil {
		t.Fatalf("RunflowNodeByKey(execute): %v", err)
	}
	claimed, won, err := store.requeueNode(ctx, run, fresh, fresh, "")
	if err != nil || !won {
		t.Fatalf("requeueNode(retry) won=%v err=%v", won, err)
	}
	if err := store.BeginRunflowNode(ctx, claimed, time.Now().UTC()); err != nil {
		t.Fatalf("BeginRunflowNode(retry): %v", err)
	}
	if err := store.FinishRunflowNode(ctx, claimed, RunflowNodeSuccess, map[string]any{"outcome": "done"},
		time.Now().UTC(), WorkflowEventNodeSucceeded, map[string]any{"status": RunflowNodeSuccess}); err != nil {
		t.Fatalf("FinishRunflowNode(retry success): %v", err)
	}

	brief := briefFor(t, store, task.ID)
	if brief.ActiveExecution != nil {
		t.Fatalf("重试成功后合并不明不该再挡：%+v", brief.ActiveExecution)
	}
	if err := runWorkflowActionError(brief); err != nil {
		t.Fatalf("重试成功后必须放行新一轮，got %v", err)
	}
}

// 「已收尾」不能顺手改掉 workflowNodeStateTerminal：recovery-pending 仍然不是
// 终态，被新留言取代时必须冻结成 cancelled。
func TestRecoveryPendingIsSettledButNotTerminal(t *testing.T) {
	if workflowNodeStateTerminal(RunflowNodePending) {
		t.Fatal("recovery-pending 不是终态：被取代时要冻结成 cancelled")
	}
	row := RunflowNode{Status: RunflowNodePending, PendingReason: RunflowNodePendingReasonRecoveryRequired}
	if !workflowNodeRowSettled(row) {
		t.Fatal("recovery-pending 必须算已收尾，否则 #86 的幽灵执行永远挡着新回合")
	}
	for _, state := range []string{RunflowNodeRunning, RunflowNodePending} {
		if workflowNodeRowSettled(RunflowNode{Status: state}) {
			t.Fatalf("%s 还会自己变化，不能算已收尾", state)
		}
	}
}

// 恢复补写 unknown 投影之后，Router 必须看得到这个节点的状态，而不是「一个节点
// 都没有」——#86 的时间线就显示 0 个节点。
func TestSituationBriefReportsUnknownFromProjection(t *testing.T) {
	ctx := context.Background()
	store, task, run := newSettledGateFixture(t)
	commitTestNodeStatus(t, store, run.ID, "execute", RunflowNodeFail)
	loaded, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	if loaded.NodeStates["execute"] != RunflowNodeFail {
		t.Fatal("missing failed node fact")
	}
	if err := store.SaveRunflowWithEvent(ctx, loaded, RunflowEvent{Type: WorkflowEventNodeUnknown}); err != nil {
		t.Fatalf("SaveRunflowWithEvent: %v", err)
	}
	brief := briefFor(t, store, task.ID)
	if brief.LatestRun == nil {
		t.Fatal("latest_run missing")
	}
	if got := brief.LatestRun.NodeSummary["total"]; got != 1 {
		t.Fatalf("node_summary total = %d, want 1", got)
	}
	// 行优先：这个节点有 fail 行，投影里的 unknown 是恢复补写的旧证据，Router 报
	// failed（口径见 effectiveNodeStatus）。关键是节点没被漏掉。
	if got := brief.LatestRun.NodeSummary["failed"]; got != 1 {
		t.Fatalf("node_summary failed = %d, want 1", got)
	}
}
