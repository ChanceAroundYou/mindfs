package mindfs

import (
	"context"
	"testing"
	"time"
)

// Runflow 主工作树的默认解析链（Runflow 改造 2026-12-17）：节点显式独立树 >
// Runflow 主工作树（任务 worktree）> worktree 未启用时回落 main checkout。
// 每个 RunflowNode 至多一棵树；共享主树的节点不各自建私有树。
//
// 注意：worktree_path 只由 ensureTaskWorktree 写入（updateTaskCore 刻意不含它），
// 所以测试给任务开 worktree 用 CreateWorktree=true，让 prepare 的兜底补建真实发生。

func prepareLeaseAttempt(t *testing.T, svc *Service, store *TaskStore, run *Runflow, node WorkflowNode, runflowNodeID string) (*WorkflowNodeWorkspaceLease, error) {
	t.Helper()
	ctx := context.Background()
	claimed, won, err := store.ClaimRunflowNode(ctx, RunflowNode{
		ID: runflowNodeID, RunID: run.ID, NodeID: node.ID, Status: RunflowNodePending,
	})
	if err != nil {
		t.Fatalf("ClaimRunflowNode %s: %v", runflowNodeID, err)
	}
	if !won {
		// 唯一 Node 模型：再次执行就地重排（复位状态、推进代数），不另开行。
		// 行 id 沿用第一次 claim 落库的那个（本次传入的 id 不会生效）。
		// Use the real transition to retire the old start time and record
		// the new generation while the previous workspace lease is held.
		if changed, err := store.RequeueRunflowNode(ctx, claimed, "workspace lease retry"); err != nil || !changed {
			t.Fatalf("requeue node: changed=%t err=%v", changed, err)
		}
		claimed, err = store.RunflowNodeByKey(ctx, run.ID, node.ID, "", 0)
		if err != nil {
			t.Fatalf("RunflowNodeByKey: %v", err)
		}
	}
	if err := store.BeginRunflowNode(ctx, claimed, time.Now().UTC()); err != nil {
		t.Fatalf("BeginRunflowNode: %v", err)
	}
	claimed.Status = RunflowNodeRunning
	return svc.PrepareWorkflowNodeWorktree(ctx, store, run, node, claimed)
}

// 任务开着 worktree 时，默认节点解析到同一条主工作树（Runflow 主树），不另建私有树。
func TestNodesDefaultToRunflowMainWorktree(t *testing.T) {
	f := newWorkflowWorktreeFixture(t, "wf-main-tree-task", "wf-main-tree-run", false, "main")
	ctx := context.Background()
	task, err := f.store.GetTask(ctx, f.run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	task.CreateWorktree = true
	task.WorktreeBranch = "wf-main-tree-branch"
	if err := f.store.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}

	leaseA, err := prepareLeaseAttempt(t, f.svc, f.store, f.run, f.node, "nr-main-a")
	if err != nil {
		t.Fatalf("lease A: %v", err)
	}
	// 同任务共享树串行：先释放 A 再拿 B 的租约（B 解析到同一条树才是本用例的判据）。
	leaseAPath := leaseA.RootPath
	leaseA.Release()
	leaseB, err := prepareLeaseAttempt(t, f.svc, f.store, f.run, f.node, "nr-main-b")
	if err != nil {
		t.Fatalf("lease B: %v", err)
	}
	defer leaseB.Release()

	if leaseAPath == "" || leaseAPath != leaseB.RootPath {
		t.Fatalf("leases resolved to %q and %q, want the same runflow main worktree", leaseAPath, leaseB.RootPath)
	}
	root, err := f.svc.Roots.GetRoot(f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if leaseB.RootPath == root.RootPath {
		t.Fatalf("lease fell back to the main checkout %q although the task has a worktree", leaseB.RootPath)
	}
	if leaseB.Entry.RunflowNodeID != "" {
		t.Fatalf("shared-main node claimed a private tree owner %q", leaseB.Entry.RunflowNodeID)
	}
}

// worktree 未启用的任务：节点回落到 main checkout，不建树。
func TestNodesFallBackToMainCheckoutWhenWorktreeDisabled(t *testing.T) {
	f := newWorkflowWorktreeFixture(t, "wf-no-tree-task", "wf-no-tree-run", false, "main")
	lease, err := prepareSharedMainTreeLease(t, f.svc, f.store, f.run, f.node, "nr-plain")
	if err != nil {
		t.Fatalf("lease: %v", err)
	}
	defer lease.Release()
	root, err := f.svc.Roots.GetRoot(f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if lease.RootPath != root.RootPath {
		t.Fatalf("lease root = %q, want main checkout %q", lease.RootPath, root.RootPath)
	}
}

// 独立树 opt-in：每个逻辑节点一行、一棵自己的树，互不共享；归属按行记。
func TestIndependentNodesGetOneWorktreeEach(t *testing.T) {
	f := newWorkflowWorktreeFixture(t, "wf-isolated-task", "wf-isolated-run", true, "main")
	// 唯一 Node 模型下两棵树来自两个逻辑节点，而不是同一节点的两条 attempt 行。
	secondNode := WorkflowNode{ID: "verify", Kind: NodeKindAgent, Params: map[string]any{"prompt": "验证", "worktree": "independent"}}
	f.run.Graph.Nodes = append(f.run.Graph.Nodes, secondNode)

	leaseA, err := prepareLeaseAttempt(t, f.svc, f.store, f.run, f.node, "nr-iso-a")
	if err != nil {
		t.Fatalf("lease A: %v", err)
	}
	defer leaseA.Release()
	leaseB, err := prepareLeaseAttempt(t, f.svc, f.store, f.run, secondNode, "nr-iso-b")
	if err != nil {
		t.Fatalf("lease B: %v", err)
	}
	defer leaseB.Release()

	if leaseA.Entry.WorktreeID == "" || leaseB.Entry.WorktreeID == "" {
		t.Fatalf("independent nodes must own trees: %+v / %+v", leaseA.Entry, leaseB.Entry)
	}
	if leaseA.Entry.Path == leaseB.Entry.Path {
		t.Fatalf("both RunflowNodes share %q; each gets exactly one worktree of its own", leaseA.Entry.Path)
	}
	if leaseA.Entry.RunflowNodeID != "nr-iso-a" || leaseB.Entry.RunflowNodeID != "nr-iso-b" {
		t.Fatalf("tree owners = %q / %q, want per-RunflowNode ownership", leaseA.Entry.RunflowNodeID, leaseB.Entry.RunflowNodeID)
	}
}

// 依赖未满足的节点不进就绪集；上游成功后下游才就绪（并行调度的准入面）。
func TestDependencyBlockedNodesWaitForUpstream(t *testing.T) {
	run := &Runflow{
		ID: "wf-dep-run", TaskID: "wf-dep-task", Revision: 1,
		Graph: WorkflowDefinition{
			Nodes: []WorkflowNode{
				{ID: "a", Kind: NodeKindAgent, Params: map[string]any{"prompt": "first"}},
				{ID: "b", Kind: NodeKindAgent, Params: map[string]any{"prompt": "second"}},
			},
			Edges: []WorkflowEdge{{From: "a", To: "b"}},
		},
		NodeStates: map[string]string{},
	}
	ready, _, err := EngineReadyNodes(run)
	if err != nil {
		t.Fatal(err)
	}
	if len(ready) != 1 || ready[0] != "a" {
		t.Fatalf("ready = %v, want only a", ready)
	}
	run.NodeStates["a"] = RunflowNodeSuccess
	ready, _, err = EngineReadyNodes(run)
	if err != nil {
		t.Fatal(err)
	}
	if len(ready) != 1 || ready[0] != "b" {
		t.Fatalf("ready = %v, want only b after a succeeds", ready)
	}
}

// 并发写共享主树的既有保证：同任务内两个共享写者不并发拿树（串行），
// 第一个仍持有时第二个进不来。
func TestConcurrentSharedWritersStaySerialized(t *testing.T) {
	f := newWorkflowWorktreeFixture(t, "wf-serial-task", "wf-serial-run", false, "main")
	ctx := context.Background()
	task, _ := f.store.GetTask(ctx, f.run.TaskID)
	task.CreateWorktree = true
	task.WorktreeBranch = "wf-serial-branch"
	if err := f.store.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}

	leaseA, err := prepareLeaseAttempt(t, f.svc, f.store, f.run, f.node, "nr-ser-a")
	if err != nil {
		t.Fatalf("lease A: %v", err)
	}
	defer leaseA.Release()

	acquired := make(chan struct{})
	errc := make(chan error, 1)
	go func() {
		leaseB, err := prepareLeaseAttempt(t, f.svc, f.store, f.run, f.node, "nr-ser-b")
		if err != nil {
			errc <- err
			return
		}
		leaseB.Release()
		close(acquired)
	}()
	select {
	case <-acquired:
		t.Fatal("second shared writer entered while the first still holds the main tree")
	case err := <-errc:
		t.Fatalf("second shared writer: %v", err)
	case <-time.After(150 * time.Millisecond):
		// 串行是期望行为：第二个写者在等。
	}
	leaseA.Release()
	select {
	case <-acquired:
	case err := <-errc:
		t.Fatalf("second shared writer after release: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("second shared writer did not acquire the released main tree")
	}
}
