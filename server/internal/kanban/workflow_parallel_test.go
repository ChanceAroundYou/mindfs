package kanban

import (
	"context"
	"errors"
	"strings"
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
	run.Graph = WorkflowDefinition{Defaults: &WorkflowDefaults{Model: "sonnet"}, Nodes: nodes, Edges: edges}
	if err := store.SaveWorkflowRun(context.Background(), run); err != nil {
		t.Fatalf("SaveWorkflowRun: %v", err)
	}
	return store, svc, run
}

func readOnlyBranch(id string) WorkflowNode {
	return WorkflowNode{ID: id, Kind: NodeKindAgent, Params: map[string]any{
		"prompt":           "分析 " + id,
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

// 配额挂起的节点不能被并发批提前放行：等待窗口内它连 attempt 都不该开始。
// 批次里只要有一个节点仍在挂起，就退回串行推进，由既有 hold 判定决定是否等待。
func TestParallelBranchesRespectNodeHold(t *testing.T) {
	ctx := context.Background()
	nodes, edges := forkGraph(readOnlyBranch("a"), readOnlyBranch("b"))
	store, svc, run := parallelBranchFixture(t, "wf-hold-task", "wf-hold-run", nodes, edges)
	svc.SetParallelBranches(true)
	runner := &overlapWorkflowRunner{hold: 10 * time.Millisecond}
	svc.SetWorkflowNodeRunner(runner)
	held := NodeRun{
		ID:        workflowNodeRunID(run.ID, "b", "", 0, 1),
		RunID:     run.ID,
		NodeID:    "b",
		Attempt:   1,
		Status:    NodeRunQueued,
		NotBefore: time.Now().UTC().Add(10 * time.Minute).Format(time.RFC3339),
	}
	if err := store.UpsertWorkflowNodeRun(ctx, held); err != nil {
		t.Fatalf("UpsertWorkflowNodeRun: %v", err)
	}

	if err := svc.AdvanceWorkflowRun(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceWorkflowRun: %v", err)
	}
	_, calls := runner.snapshot()
	if calls != 1 {
		t.Fatalf("calls=%d, want only the non-held branch to run", calls)
	}
	reloaded, err := store.WorkflowRunForTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("WorkflowRunForTask: %v", err)
	}
	if got := reloaded.NodeStates["a"]; got != NodeRunSuccess {
		t.Fatalf("node a state = %q, want success", got)
	}
	if got := reloaded.NodeStates["b"]; got == NodeRunSuccess {
		t.Fatalf("held node b must not run before its hold expires, state = %q", got)
	}
}

// 一个分支失败时不能在其他分支还在跑的时候结算整轮：并发批里每个节点收尾
// 看到的同级状态是 pending，直接投影会提前发 run_failed，Router 可能据此
// 抢先动作。结算要等批次全部落定后只做一次。
func TestParallelBranchesDeferTerminalSettlementUntilBatchDrains(t *testing.T) {
	ctx := context.Background()
	nodes, edges := forkGraph(readOnlyBranch("a"), readOnlyBranch("b"))
	store, svc, run := parallelBranchFixture(t, "wf-settle-task", "wf-settle-run", nodes, edges)
	svc.SetParallelBranches(true)
	runner := &gatedWorkflowRunner{
		failNode: "a",
		started:  make(chan string, 2),
		release:  make(chan struct{}),
	}
	svc.SetWorkflowNodeRunner(runner)
	defer func() {
		select {
		case <-runner.release:
		default:
			close(runner.release)
		}
	}()
	activities := NewActivityStore(store.db)
	if err := activities.Insert(ctx, &TaskActivity{
		ID: run.ID + ":reply", TaskID: run.TaskID, Type: ActivityTypeAgentReply,
		Status: ActivityStatusRunning, RunID: run.ID,
	}); err != nil {
		t.Fatalf("seed run reply activity: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- svc.AdvanceWorkflowRun(ctx, store, run.TaskID) }()
	for i := 0; i < 2; i++ {
		select {
		case <-runner.started:
		case <-time.After(5 * time.Second):
			t.Fatalf("branches did not start: %d/2", i)
		}
	}
	waitForNodeStatus(t, store, run.ID, "a", NodeRunFail)
	// 给失败分支的收尾留出窗口：b 仍在阻塞，回复行不能先变成 failed。
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		a := activityEventually(t, activities, run.ID)
		if a.Status != ActivityStatusRunning {
			t.Fatalf("reply activity settled to %q while branch b is still running", a.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(runner.release)
	if err := <-done; err != nil && !strings.Contains(err.Error(), "branch failed") {
		t.Fatalf("AdvanceWorkflowRun: %v", err)
	}
	if a := activityEventually(t, activities, run.ID); a.Status != ActivityStatusFailed {
		t.Fatalf("reply activity status = %q, want failed after the batch drains", a.Status)
	}
}

func activityEventually(t *testing.T, store *ActivityStore, runID string) *TaskActivity {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		activity, err := store.ActivityByRunID(context.Background(), runID)
		if err == nil && activity != nil {
			return activity
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("ActivityByRunID never succeeded for %s", runID)
	return nil
}

func waitForNodeStatus(t *testing.T, store *TaskStore, runID, nodeID string, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runs, err := store.ListWorkflowNodeRuns(context.Background(), runID)
		if err == nil {
			for _, nr := range runs {
				if nr.NodeID == nodeID && nr.Status == want {
					return
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("node %s never reached %s", nodeID, want)
}

type gatedWorkflowRunner struct {
	failNode string
	started  chan string
	release  chan struct{}
}

func (r *gatedWorkflowRunner) EnsureWorkflowNodeSession(_ context.Context, exec WorkflowNodeExecution) (string, error) {
	return "sess-" + exec.Node.ID, nil
}

func (r *gatedWorkflowRunner) RunWorkflowNode(ctx context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
	r.started <- exec.Node.ID
	if exec.Node.ID == r.failNode {
		return WorkflowNodeResult{}, errors.New("branch failed")
	}
	select {
	case <-r.release:
	case <-ctx.Done():
		return WorkflowNodeResult{}, ctx.Err()
	}
	return WorkflowNodeResult{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": exec.Node.ID}}, nil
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
