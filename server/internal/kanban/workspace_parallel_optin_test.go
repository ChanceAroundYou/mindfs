package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWorkflowNodeWorkspaceConcurrentSharedTreeWriteIntent(t *testing.T) {
	cases := []struct {
		name   string
		params map[string]any
		want   bool
	}{
		{name: "default false", params: nil, want: false},
		{name: "explicit false", params: map[string]any{"concurrent_shared_tree_write": false}, want: false},
		{name: "explicit true", params: map[string]any{"concurrent_shared_tree_write": true}, want: true},
		{name: "string rejected", params: map[string]any{"concurrent_shared_tree_write": "true"}, want: false},
		{name: "number rejected", params: map[string]any{"concurrent_shared_tree_write": 1}, want: false},
		{name: "nil rejected", params: map[string]any{"concurrent_shared_tree_write": nil}, want: false},
		{name: "typo rejected", params: map[string]any{"concurrent_shared_tree_writes": true}, want: false},
		{name: "read only disables", params: map[string]any{"writes_workspace": false, "concurrent_shared_tree_write": true}, want: false},
		{name: "plan mode disables", params: map[string]any{"plan_mode": true, "concurrent_shared_tree_write": true}, want: false},
		{name: "independent worktree disables", params: map[string]any{"worktree": "independent", "concurrent_shared_tree_write": true}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := WorkflowNodeWorkspaceOf(WorkflowNode{ID: "n", Kind: NodeKindAgent, Params: tc.params})
			if got.ConcurrentSharedTreeWrite != tc.want {
				t.Fatalf("ConcurrentSharedTreeWrite = %v, want %v", got.ConcurrentSharedTreeWrite, tc.want)
			}
		})
	}
	defaults := WorkflowNodeWorkspaceOf(WorkflowNode{ID: "n", Kind: NodeKindAgent})
	if !defaults.WritesWorkspace || defaults.Independent || defaults.ConcurrentSharedTreeWrite {
		t.Fatalf("default node workspace intent = %+v, want writable shared-tree serial by default", defaults)
	}
}

func claimBeginSharedMainTreeRunflowNode(t *testing.T, store *TaskStore, run *Runflow, node WorkflowNode, runflowNodeID string) RunflowNode {
	t.Helper()
	ctx := context.Background()
	claimed, won, err := store.ClaimRunflowNode(ctx, RunflowNode{
		ID: runflowNodeID, RunID: run.ID, NodeID: node.ID, Attempt: 1, Status: RunflowNodeQueued,
	})
	if err != nil || !won {
		t.Fatalf("ClaimRunflowNode %s won=%v err=%v", runflowNodeID, won, err)
	}
	if err := store.BeginRunflowNode(ctx, claimed, time.Now().UTC()); err != nil {
		t.Fatalf("BeginRunflowNode: %v", err)
	}
	claimed.Status = RunflowNodeRunning
	return claimed
}

func concurrentSharedTreeWriterNode(id string) WorkflowNode {
	return WorkflowNode{ID: id, Kind: NodeKindAgent, Params: map[string]any{
		"prompt":                       "opt-in 共享树写节点 " + id,
		"concurrent_shared_tree_write": true,
	}}
}

func defaultSharedTreeWriterNode(id string) WorkflowNode {
	return WorkflowNode{ID: id, Kind: NodeKindAgent, Params: map[string]any{"prompt": "默认共享树写节点 " + id}}
}

type asyncWorkflowLease struct {
	lease *WorkflowNodeWorkspaceLease
	err   error
}

func prepareSharedMainTreeLeaseAsync(svc *Service, store *TaskStore, run *Runflow, node WorkflowNode, nr RunflowNode) <-chan asyncWorkflowLease {
	ch := make(chan asyncWorkflowLease, 1)
	go func() {
		lease, err := svc.PrepareWorkflowNodeWorktree(context.Background(), store, run, node, nr)
		ch <- asyncWorkflowLease{lease: lease, err: err}
	}()
	return ch
}

func expectNoSharedMainTreeLease(t *testing.T, ch <-chan asyncWorkflowLease, wait time.Duration) {
	t.Helper()
	select {
	case res := <-ch:
		if res.err == nil && res.lease != nil {
			res.lease.Release()
		}
		t.Fatalf("PrepareWorkflowNodeWorktree returned early: lease=%v err=%v", res.lease != nil, res.err)
	case <-time.After(wait):
	}
}

func expectSharedMainTreeLease(t *testing.T, ch <-chan asyncWorkflowLease, timeout time.Duration) *WorkflowNodeWorkspaceLease {
	t.Helper()
	select {
	case res := <-ch:
		if res.err != nil {
			t.Fatalf("PrepareWorkflowNodeWorktree: %v", res.err)
		}
		if res.lease == nil {
			t.Fatal("PrepareWorkflowNodeWorktree returned nil lease")
		}
		return res.lease
	case <-time.After(timeout):
		t.Fatal("timed out waiting for PrepareWorkflowNodeWorktree")
		return nil
	}
}

func TestPrepareSharedMainTreeOptInNodesRunConcurrentlySameTask(t *testing.T) {
	f := newWorkflowWorktreeFixture(t, "optin-same-task", "optin-same-run", false, "main")
	node1 := concurrentSharedTreeWriterNode("build-1")
	node2 := concurrentSharedTreeWriterNode("build-2")
	nr1 := claimBeginSharedMainTreeRunflowNode(t, f.store, f.run, node1, "nr-optin-1")
	nr2 := claimBeginSharedMainTreeRunflowNode(t, f.store, f.run, node2, "nr-optin-2")

	lease1, err := f.svc.PrepareWorkflowNodeWorktree(context.Background(), f.store, f.run, node1, nr1)
	if err != nil {
		t.Fatalf("lease1: %v", err)
	}
	defer lease1.Release()
	if f.svc.WriterGate.IsHeld(f.run.TaskID, "") {
		t.Fatal("opt-in node acquired the task-level writer gate")
	}
	if !f.svc.WriterGate.IsWorkspaceHeld(lease1.RootPath, "main") {
		t.Fatal("opt-in node did not hold the shared workspace gate")
	}

	ch := prepareSharedMainTreeLeaseAsync(f.svc, f.store, f.run, node2, nr2)
	lease2 := expectSharedMainTreeLease(t, ch, 2*time.Second)
	defer lease2.Release()
	if f.svc.WriterGate.IsHeld(f.run.TaskID, "") {
		t.Fatal("two opt-in nodes acquired the task-level writer gate")
	}

	// 保留物理树共享锁：合并/收尾等独占写者必须等所有共享写者退出。
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if _, err := f.svc.AcquireNodeWriter(ctx, lease1.RootPath, "main"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("exclusive writer err = %v, want it to wait for both opt-in nodes", err)
	}
}

func TestPrepareSharedMainTreeOptInDoesNotSerializeWithDefaultNodes(t *testing.T) {
	f := newWorkflowWorktreeFixture(t, "optin-mix-task", "optin-mix-run", false, "main")
	default1 := defaultSharedTreeWriterNode("build-default-1")
	optIn := concurrentSharedTreeWriterNode("build-optin")
	default2 := defaultSharedTreeWriterNode("build-default-2")
	nrDefault1 := claimBeginSharedMainTreeRunflowNode(t, f.store, f.run, default1, "nr-mix-default-1")
	nrOptIn := claimBeginSharedMainTreeRunflowNode(t, f.store, f.run, optIn, "nr-mix-optin")
	nrDefault2 := claimBeginSharedMainTreeRunflowNode(t, f.store, f.run, default2, "nr-mix-default-2")

	leaseDefault1, err := f.svc.PrepareWorkflowNodeWorktree(context.Background(), f.store, f.run, default1, nrDefault1)
	if err != nil {
		t.Fatalf("default1 lease: %v", err)
	}
	defer leaseDefault1.Release()
	if !f.svc.WriterGate.IsHeld(f.run.TaskID, "") {
		t.Fatal("default node should hold the task-level writer gate")
	}

	// opt-in 节点跳过任务级锁：默认节点持锁时它也能立刻拿到共享树许可。
	optCh := prepareSharedMainTreeLeaseAsync(f.svc, f.store, f.run, optIn, nrOptIn)
	leaseOptIn := expectSharedMainTreeLease(t, optCh, 2*time.Second)
	defer leaseOptIn.Release()

	// 默认节点之间仍由任务级锁串行，且不会被 opt-in 节点阻挡。
	default2Ch := prepareSharedMainTreeLeaseAsync(f.svc, f.store, f.run, default2, nrDefault2)
	expectNoSharedMainTreeLease(t, default2Ch, 150*time.Millisecond)
	leaseDefault1.Release()
	leaseDefault2 := expectSharedMainTreeLease(t, default2Ch, 2*time.Second)
	defer leaseDefault2.Release()
}

func TestPrepareSharedMainTreeSwitchOffDisablesOptIn(t *testing.T) {
	f := newWorkflowWorktreeFixture(t, "optin-switch-task", "optin-switch-run", false, "main")
	f.svc.SetParallelMainTree(false)
	node1 := concurrentSharedTreeWriterNode("build-1")
	node2 := concurrentSharedTreeWriterNode("build-2")
	nr1 := claimBeginSharedMainTreeRunflowNode(t, f.store, f.run, node1, "nr-switch-optin-1")
	nr2 := claimBeginSharedMainTreeRunflowNode(t, f.store, f.run, node2, "nr-switch-optin-2")

	lease1, err := f.svc.PrepareWorkflowNodeWorktree(context.Background(), f.store, f.run, node1, nr1)
	if err != nil {
		t.Fatalf("lease1: %v", err)
	}
	defer lease1.Release()

	// kill switch 下 opt-in 也走独占锁，其他写者（含独占）都必须等待。
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if _, err := f.svc.AcquireNodeWriter(ctx, lease1.RootPath, "main"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("exclusive writer err = %v, want deadline while opt-in node holds exclusive gate under switch off", err)
	}
	ch := prepareSharedMainTreeLeaseAsync(f.svc, f.store, f.run, node2, nr2)
	expectNoSharedMainTreeLease(t, ch, 150*time.Millisecond)

	lease1.Release()
	lease2 := expectSharedMainTreeLease(t, ch, 2*time.Second)
	lease2.Release()
}

func TestPrepareSharedMainTreeInvalidOptInKeepsSameTaskSerial(t *testing.T) {
	f := newWorkflowWorktreeFixture(t, "optin-invalid-task", "optin-invalid-run", false, "main")
	node1 := WorkflowNode{ID: "build-1", Kind: NodeKindAgent, Params: map[string]any{
		"prompt":                       "非法 opt-in 节点 1",
		"concurrent_shared_tree_write": "true",
	}}
	node2 := WorkflowNode{ID: "build-2", Kind: NodeKindAgent, Params: map[string]any{
		"prompt":                       "非法 opt-in 节点 2",
		"concurrent_shared_tree_write": 1,
	}}
	nr1 := claimBeginSharedMainTreeRunflowNode(t, f.store, f.run, node1, "nr-invalid-1")
	nr2 := claimBeginSharedMainTreeRunflowNode(t, f.store, f.run, node2, "nr-invalid-2")

	lease1, err := f.svc.PrepareWorkflowNodeWorktree(context.Background(), f.store, f.run, node1, nr1)
	if err != nil {
		t.Fatalf("lease1: %v", err)
	}
	defer lease1.Release()
	if !f.svc.WriterGate.IsHeld(f.run.TaskID, "") {
		t.Fatal("invalid opt-in value should fall back to default serial task gate")
	}
	ch := prepareSharedMainTreeLeaseAsync(f.svc, f.store, f.run, node2, nr2)
	expectNoSharedMainTreeLease(t, ch, 150*time.Millisecond)
	lease1.Release()
	lease2 := expectSharedMainTreeLease(t, ch, 2*time.Second)
	lease2.Release()
}

func TestAcquireWorkflowSharedTreeWriterReadOnlyOptInIsNoop(t *testing.T) {
	svc := NewService(testRoots{})
	svc.SetWriterGate(NewWriterGate())
	node := WorkflowNode{ID: "inspect", Kind: NodeKindAgent, Params: map[string]any{
		"writes_workspace":             false,
		"concurrent_shared_tree_write": true,
	}}
	release, err := svc.AcquireWorkflowSharedTreeWriter(context.Background(), "task-readonly", node, "/trees/shared", "main")
	if err != nil {
		t.Fatalf("read-only acquire: %v", err)
	}
	release()
	if svc.WriterGate.IsWorkspaceHeld("/trees/shared", "main") {
		t.Fatal("read-only opt-in node acquired the workspace gate")
	}
}
