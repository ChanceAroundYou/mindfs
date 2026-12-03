package kanban

import (
	"context"
	"sync"
	"testing"
	"time"
)

// overlapWorkflowRunner 记录同时执行的节点数；hold 足够长，让同批节点必然重叠，
// 串行执行时则只有一个活跃。Ensure 按节点返回独立会话，避免会话锁干扰并发测量。
type overlapWorkflowRunner struct {
	mu        sync.Mutex
	active    int
	maxActive int
	calls     int
	hold      time.Duration
}

func (r *overlapWorkflowRunner) EnsureWorkflowNodeSession(_ context.Context, exec WorkflowNodeExecution) (string, error) {
	return "sess-" + exec.Node.ID, nil
}

func (r *overlapWorkflowRunner) RunWorkflowNode(ctx context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
	r.mu.Lock()
	r.active++
	r.calls++
	if r.active > r.maxActive {
		r.maxActive = r.active
	}
	r.mu.Unlock()
	select {
	case <-time.After(r.hold):
	case <-ctx.Done():
	}
	r.mu.Lock()
	r.active--
	r.mu.Unlock()
	return WorkflowNodeResult{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": exec.Node.ID}}, nil
}

func (r *overlapWorkflowRunner) snapshot() (maxActive, calls int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.maxActive, r.calls
}

func parallelBranchFixture(t *testing.T, taskID, runID string, nodes []WorkflowNode, edges []WorkflowEdge) (*TaskStore, *Service, *WorkflowRun) {
	t.Helper()
	store, svc, run, _ := newWorkflowAttemptFixture(t, taskID, runID)
	run.Graph = WorkflowDefinition{Nodes: nodes, Edges: edges}
	if err := store.SaveWorkflowRun(context.Background(), run); err != nil {
		t.Fatalf("SaveWorkflowRun: %v", err)
	}
	return store, svc, run
}

func readOnlyBranch(id string) WorkflowNode {
	return WorkflowNode{ID: id, Kind: NodeKindAgent, Params: map[string]any{
		"prompt":          "分析 " + id,
		"writes_workspace": false,
	}}
}

func forkGraph(a, b WorkflowNode) ([]WorkflowNode, []WorkflowEdge) {
	start := WorkflowNode{ID: "start", Kind: NodeKindNotify, Params: map[string]any{"message": "开工"}}
	join := WorkflowNode{ID: "join", Kind: NodeKindNotify, Params: map[string]any{"message": "汇合"}}
	return []WorkflowNode{start, a, b, join}, []WorkflowEdge{
		{From: "start", To: a.ID},
		{From: "start", To: b.ID},
		{From: a.ID, To: "join"},
		{From: b.ID, To: "join"},
	}
}

// 开关关闭时保持原语义：一次只推进一个节点。
func TestParallelBranchesOffKeepsSerialDispatch(t *testing.T) {
	ctx := context.Background()
	nodes, edges := forkGraph(readOnlyBranch("a"), readOnlyBranch("b"))
	store, svc, run := parallelBranchFixture(t, "wf-serial-task", "wf-serial-run", nodes, edges)
	svc.SetParallelBranches(false)
	runner := &overlapWorkflowRunner{hold: 80 * time.Millisecond}
	svc.SetWorkflowNodeRunner(runner)

	if err := svc.AdvanceWorkflowRun(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceWorkflowRun: %v", err)
	}
	maxActive, calls := runner.snapshot()
	if calls != 2 || maxActive != 1 {
		t.Fatalf("calls=%d maxActive=%d, want 2 serial calls", calls, maxActive)
	}
	assertNodeStates(t, store, run, map[string]string{
		"start": NodeRunSuccess, "a": NodeRunSuccess, "b": NodeRunSuccess, "join": NodeRunSuccess,
	})
}

// 开关打开且前沿全是只读 Agent 节点时，两个分支必须同时在跑。
func TestParallelBranchesRunsReadOnlyNodesConcurrently(t *testing.T) {
	ctx := context.Background()
	nodes, edges := forkGraph(readOnlyBranch("a"), readOnlyBranch("b"))
	store, svc, run := parallelBranchFixture(t, "wf-parallel-task", "wf-parallel-run", nodes, edges)
	svc.SetParallelBranches(true)
	runner := &overlapWorkflowRunner{hold: 80 * time.Millisecond}
	svc.SetWorkflowNodeRunner(runner)

	if err := svc.AdvanceWorkflowRun(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceWorkflowRun: %v", err)
	}
	maxActive, calls := runner.snapshot()
	if calls != 2 || maxActive < 2 {
		t.Fatalf("calls=%d maxActive=%d, want both read-only branches in flight", calls, maxActive)
	}
	assertNodeStates(t, store, run, map[string]string{
		"start": NodeRunSuccess, "a": NodeRunSuccess, "b": NodeRunSuccess, "join": NodeRunSuccess,
	})
	nruns, err := store.ListWorkflowNodeRuns(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListWorkflowNodeRuns: %v", err)
	}
	for _, id := range []string{"a", "b"} {
		seen := 0
		for _, nr := range nruns {
			if nr.NodeID == id {
				seen++
			}
		}
		if seen != 1 {
			t.Fatalf("node %s has %d node runs, want exactly one", id, seen)
		}
	}
}

// 写节点永远不进并发批：共享主树与合并都由 writer gate 串行化。
func TestParallelBranchesKeepWriterNodesSerial(t *testing.T) {
	ctx := context.Background()
	writerA := WorkflowNode{ID: "a", Kind: NodeKindAgent, Params: map[string]any{"prompt": "写 A"}}
	writerB := WorkflowNode{ID: "b", Kind: NodeKindAgent, Params: map[string]any{"prompt": "写 B"}}
	nodes, edges := forkGraph(writerA, writerB)
	store, svc, run := parallelBranchFixture(t, "wf-writer-task", "wf-writer-run", nodes, edges)
	svc.SetParallelBranches(true)
	runner := &overlapWorkflowRunner{hold: 80 * time.Millisecond}
	svc.SetWorkflowNodeRunner(runner)

	if err := svc.AdvanceWorkflowRun(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceWorkflowRun: %v", err)
	}
	maxActive, calls := runner.snapshot()
	if calls != 2 || maxActive != 1 {
		t.Fatalf("calls=%d maxActive=%d, writer nodes must stay serial", calls, maxActive)
	}
}

func assertNodeStates(t *testing.T, store *TaskStore, run *WorkflowRun, want map[string]string) {
	t.Helper()
	reloaded, err := store.WorkflowRunForTask(context.Background(), run.TaskID)
	if err != nil {
		t.Fatalf("WorkflowRunForTask: %v", err)
	}
	for id, state := range want {
		if got := reloaded.NodeStates[id]; got != state {
			t.Fatalf("node %s state = %q, want %q (states=%v)", id, got, state, reloaded.NodeStates)
		}
	}
}