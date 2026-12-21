package kanban

import (
	"context"
	"testing"
)

// message_agent 默认投给「最近一轮 workflow 的节点会话」，而不是任务主会话。
// 节点各有自己的 worktree；续聊必须回到那个目录，否则会在主干或任务树上跑。
func TestLatestWorkflowWorkerSessionFollowsMostRecentNodeAttempt(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-worker-task", "wf-worker-run", workflowCommentTestGraph)
	build := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	review := startWorkflowAgentNode(t, store, run.ID, "review", "sess-review")
	if _, err := store.db.Exec(`UPDATE runflow_nodes SET worktree_path=? WHERE id=?`, "/wt/review", review.ID); err != nil {
		t.Fatalf("set worktree: %v", err)
	}
	// 明确把 build 变得更旧，避免同一纳秒内插入时排序不确定。
	if _, err := store.db.Exec(`UPDATE runflow_nodes SET updated_at=? WHERE id=?`, "2026-01-01T00:00:00Z", build.ID); err != nil {
		t.Fatalf("age build: %v", err)
	}

	node, ok, err := store.LatestWorkflowWorkerSession(ctx, run.TaskID)
	if err != nil || !ok {
		t.Fatalf("LatestWorkflowWorkerSession ok=%v err=%v", ok, err)
	}
	if node.SessionKey != "sess-review" || node.WorktreePath != "/wt/review" {
		t.Fatalf("node = %#v, want the most recent worker session and its worktree", node)
	}
	key, path, ok, err := svc.LatestWorkflowWorkerSession(ctx, root.ID, run.TaskID)
	if err != nil || !ok || key != "sess-review" || path != "/wt/review" {
		t.Fatalf("service resolution = (%q,%q,%v,%v), want the review session and worktree", key, path, ok, err)
	}
}

func TestLatestWorkflowWorkerSessionIgnoresNodesWithoutSession(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "wf-nosess-task", "wf-nosess-run", workflowCommentTestGraph)
	// queued 节点没有会话：不能作为续聊目标。
	nr := RunflowNode{ID: runflowNodeID(run.ID, "build", "", 0), RunID: run.ID, NodeID: "build", Status: RunflowNodePending}
	if _, _, err := store.ClaimRunflowNode(ctx, nr); err != nil {
		t.Fatalf("ClaimRunflowNode: %v", err)
	}
	if _, ok, err := store.LatestWorkflowWorkerSession(ctx, run.TaskID); err != nil || ok {
		t.Fatalf("ok=%v err=%v, want no worker session", ok, err)
	}
}

func TestLatestWorkflowWorkerSessionDoesNotResurrectUnboundHistory(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "unbound-task", "unbound-run", workflowCommentTestGraph)
	old := startWorkflowAgentNode(t, store, run.ID, "build", "obsolete")
	// 唯一 Node 模型：重试是就地重排而非新行。模拟重排后的形状：
	// 行回到 queued、旧会话绑定被清掉（重排未预填会话）。
	if _, err := store.db.Exec(`UPDATE runflow_nodes SET status=?, session_key='', execution_gen=? WHERE id=?`,
		RunflowNodePending, old.ExecutionGen+1, old.ID); err != nil {
		t.Fatalf("reset node row: %v", err)
	}
	if n, ok, err := store.LatestWorkflowWorkerSession(ctx, run.TaskID); ok || err != nil {
		t.Fatalf("selected cleared binding %q: %v", n.SessionKey, err)
	}
}
