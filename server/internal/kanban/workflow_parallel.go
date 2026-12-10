package kanban

import (
	"context"
	"sync"
)

// workflowParallelBranchLimit 是一批并发推进的只读节点上限的默认值。只读 Agent
// 节点不写工作树，并发的主要成本是上游模型额度与事件流；上限保持小而有界。
// 运行时上限可由 SetParallelBranchLimit 覆盖，默认值保持 4。
const workflowParallelBranchLimit = 4

// SetParallelBranchLimit 配置一批并发推进的只读节点上限。limit = 0 表示不额外
// 限流：就绪前沿里所有只读分支同批并发。未调用时沿用默认
// workflowParallelBranchLimit。装配期调一次。
func (s *Service) SetParallelBranchLimit(limit int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.parallelBranchLimit = &limit
	s.mu.Unlock()
}

// ParallelBranchLimit 报告当前生效的只读分支并发上限。未配置时返回默认值；
// 0 表示不额外限流。
func (s *Service) ParallelBranchLimit() int {
	if s == nil {
		return workflowParallelBranchLimit
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.parallelBranchLimit == nil {
		return workflowParallelBranchLimit
	}
	return *s.parallelBranchLimit
}

// parallelReadyNodes 从当前就绪前沿里挑出可以同批推进的节点：全部是只读 Agent
// 节点时最多并发 ParallelBranchLimit() 个（0 表示不限流，取整个前沿）。写节点
// （writes_workspace 默认为 true）不参与并发——共享主树上的写必须串行，独立
// worktree 的合并也由 writer gate 串行化；混合前沿（含写节点、条件或人工门）
// 保持原串行顺序。loop 正在迭代时整批让路。
func (s *Service) parallelReadyNodes(run *WorkflowRun, ready []string) []WorkflowNode {
	if s == nil || run == nil || !s.ParallelBranches() || len(ready) < 2 {
		return nil
	}
	if _, ok := runningWorkflowLoopNode(run); ok {
		return nil
	}
	limit := s.ParallelBranchLimit()
	batch := make([]WorkflowNode, 0, len(ready))
	for _, id := range ready {
		node, ok := run.Graph.node(id)
		if !ok || node.Kind != NodeKindAgent {
			return nil
		}
		// 混合前沿（含写节点、条件或人工门）保持原串行顺序，不改变既有语义。
		if WorkflowNodeWorkspaceOf(node).WritesWorkspace {
			return nil
		}
		batch = append(batch, node)
		if limit > 0 && len(batch) >= limit {
			break
		}
	}
	if len(batch) < 2 {
		return nil
	}
	return batch
}

// workflowBatchProjectionKey 标记「本次节点收尾属于并发批」：批次里同级节点
// 看到的还是 pending，逐节点投影会在兄弟分支仍在跑时提前结算整轮（发
// run_failed / 写失败回复）。批内跳过任务级投影，等批次落定后由 driver 统一做。
type workflowBatchProjectionKey struct{}

func deferWorkflowBatchProjection(ctx context.Context) context.Context {
	return context.WithValue(ctx, workflowBatchProjectionKey{}, true)
}

func workflowBatchProjectionDeferred(ctx context.Context) bool {
	deferred, _ := ctx.Value(workflowBatchProjectionKey{}).(bool)
	return deferred
}

// runReadyNodeBatch 并发执行一批只读 Agent 节点。每个 goroutine 持有独立的
// Run 快照：节点终态投影的 CAS 冲突重试会整体替换 *run，共享指针会在并行时
// 数据竞争。各节点只写自己的 NodeRun 与自己的状态键，冲突重试后收敛。
//
// 批次里只要有一个节点仍处在配额挂起窗口内，就返回 ran=false 退回串行推进：
// 等待由既有 hold 判定负责，并发批不能提前放行挂起节点。
func (s *Service) runReadyNodeBatch(ctx context.Context, store *TaskStore, run *WorkflowRun, nodes []WorkflowNode) (bool, error) {
	nodeRuns := make([]NodeRun, len(nodes))
	for i, node := range nodes {
		nr, err := s.workflowAttemptForReadyNode(ctx, store, run, node)
		if err != nil {
			return false, err
		}
		if _, held := nodeRunHoldUntil(nr); held {
			return false, nil
		}
		nodeRuns[i] = nr
	}
	errs := make([]error, len(nodes))
	var wg sync.WaitGroup
	for i, node := range nodes {
		i, node := i, node
		wg.Add(1)
		go func() {
			defer wg.Done()
			clone := cloneWorkflowRunForParallel(run)
			_, errs[i] = s.RunWorkflowNodeAttempt(deferWorkflowBatchProjection(ctx), store, clone, node, nodeRuns[i])
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return true, nil
	}
	for _, err := range errs {
		if err != nil {
			return true, err
		}
	}
	return true, nil
}

// cloneWorkflowRunForParallel 复制 Run 里会被节点收尾改写的映射；Graph 与
// LoopState 是只读快照，并行批次不推进 loop，保持共享。
func cloneWorkflowRunForParallel(run *WorkflowRun) *WorkflowRun {
	if run == nil {
		return nil
	}
	clone := *run
	clone.NodeStates = cloneStringMap(run.NodeStates)
	clone.SelectedRoutes = cloneStringMap(run.SelectedRoutes)
	if run.NodeOutputs != nil {
		clone.NodeOutputs = make(map[string]map[string]any, len(run.NodeOutputs))
		for k, v := range run.NodeOutputs {
			clone.NodeOutputs[k] = v
		}
	}
	return &clone
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
