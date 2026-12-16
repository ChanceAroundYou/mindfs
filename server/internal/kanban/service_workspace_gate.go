package kanban

import (
	"context"
	"strings"
	"sync"
)

// D10/D15：Agent 节点的 workspace 声明与物理工作树写互斥。
//
// 默认（node.Params 未声明）：节点会写 workspace，使用 Task 的主工作树，
// 并必须取得该物理树的 writer gate。只有显式 `writes_workspace=false` 的节点
// 才被视为只读，不占 gate、可以与其他节点并发。`worktree=independent` 是 D10
// 批准的显式 opt-in；独立工作树的物理路径不同，所以天然可与别的树并发。

const workflowNodeParamConcurrentSharedTreeWrite = "concurrent_shared_tree_write"

// WorkflowNodeWorkspace 是一次节点执行的 workspace 意图。
type WorkflowNodeWorkspace struct {
	// WritesWorkspace 默认 true。解析失败（类型不对）也保持 true：拿不准时
	// 按写节点处理，宁可多串行一次，也不能把写者当只读放行。
	WritesWorkspace bool
	// Declared 表示节点参数里**显式**写了 writes_workspace。缺省的 true 只用于
	// writer gate 互斥，不构成「本轮必须写文件」的承诺；证据门只对显式声明的
	// 节点要求写操作证据（见 api.workflow_output_repair）。
	Declared bool
	// Independent 表示节点显式声明独立 worktree（D10 opt-in）。
	Independent bool
	// ConcurrentSharedTreeWrite 表示节点显式 opt-in：在共享主树上跳过任务级
	// 串行锁，但仍保留物理树共享锁。默认 false；只读节点、独立 worktree 节点
	// 与非 bool 值一律回落 false，保持默认串行。
	ConcurrentSharedTreeWrite bool
}

// WorkflowNodeWorkspaceOf 读取节点参数。未知的 worktree 值一律回落共享主树，
// 因为共享 + gate 是更安全的一侧；拼错不能悄悄变成独立树。
//
// plan_mode=true 的节点一律按只读处理：Plan 模式在 agent 侧本来就是「只出方案、
// 不改文件」，这里再兜一层，AI 生成或手写的图漏写 `writes_workspace` 时也不会
// 占住共享树的 writer gate、更不会把规划产物合并回去。
func WorkflowNodeWorkspaceOf(node WorkflowNode) WorkflowNodeWorkspace {
	ws := WorkflowNodeWorkspace{WritesWorkspace: true}
	if v, ok := node.Params["writes_workspace"].(bool); ok {
		ws.WritesWorkspace = v
		ws.Declared = true
	}
	if plan, ok := node.Params["plan_mode"].(bool); ok && plan {
		ws.WritesWorkspace = false
	}
	if v, ok := node.Params["worktree"].(string); ok && strings.TrimSpace(v) == "independent" {
		ws.Independent = true
	}
	if v, ok := node.Params[workflowNodeParamConcurrentSharedTreeWrite].(bool); ok && v {
		ws.ConcurrentSharedTreeWrite = true
	}
	// 并发写共享主树只对真正写共享树的节点有意义：只读节点不取 gate，
	// 独立 worktree 节点走自己的树独占路径。其他组合一律回落默认串行。
	if !ws.WritesWorkspace || ws.Independent {
		ws.ConcurrentSharedTreeWrite = false
	}
	return ws
}

// AcquireNodeWriter 取得物理工作树的写入权。path 是实际目录，branch 是该树
// 当前分支。Service 没有共享 gate 时 fail closed。
func (s *Service) AcquireNodeWriter(ctx context.Context, workspacePath, branch string) (func(), error) {
	gate, err := s.writerGateForWrite()
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(workspacePath) == "" && strings.TrimSpace(branch) == "" {
		return nil, ErrWorkflowWorkspaceIdentityMissing
	}
	return gate.AcquireWorkspace(ctx, workspacePath, branch)
}

func (s *Service) writerGateForWrite() (*WriterGate, error) {
	if s == nil {
		return nil, ErrWorkflowWriterGateUnavailable
	}
	s.mu.Lock()
	gate := s.WriterGate
	s.mu.Unlock()
	if gate == nil {
		return nil, ErrWorkflowWriterGateUnavailable
	}
	return gate, nil
}

// AcquireWorkflowNodeWriter 按节点声明的 workspace intent 取 gate。只读节点
// 直接返回 no-op release；写节点走 app 级共享 gate 的独占许可。
func (s *Service) AcquireWorkflowNodeWriter(ctx context.Context, node WorkflowNode, workspacePath, branch string) (func(), error) {
	if !WorkflowNodeWorkspaceOf(node).WritesWorkspace {
		return func() {}, nil
	}
	return s.AcquireNodeWriter(ctx, workspacePath, branch)
}

// AcquireWorkflowSharedTreeWriter 是共享主树上写节点的许可：并行开启时默认取
// 「任务内串行 + 物理树共享」两把锁；显式 opt-in 的节点跳过任务级串行锁，只取
// 物理树共享锁；总开关关闭时退回独占物理锁（旧行为），opt-in 不能绕过。
//
// 两个层次缺一不可：只要物理共享锁，同一任务的两个默认并行节点会同时写一个
// checkout；只要任务锁，不同任务之间仍然互斥。合并/收尾仍走 AcquireNodeWriter
// 的独占锁，会等所有共享写者退出。
func (s *Service) AcquireWorkflowSharedTreeWriter(ctx context.Context, taskID string, node WorkflowNode, workspacePath, branch string) (func(), error) {
	intent := WorkflowNodeWorkspaceOf(node)
	if !intent.WritesWorkspace {
		return func() {}, nil
	}
	if !s.ParallelMainTree() {
		return s.AcquireNodeWriter(ctx, workspacePath, branch)
	}
	gate, err := s.writerGateForWrite()
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(workspacePath) == "" && strings.TrimSpace(branch) == "" {
		return nil, ErrWorkflowWorkspaceIdentityMissing
	}
	var releaseTask func()
	if !intent.ConcurrentSharedTreeWrite {
		releaseTask, err = gate.Acquire(ctx, taskID, "")
		if err != nil {
			return nil, err
		}
	}
	releaseTree, err := gate.AcquireWorkspaceShared(ctx, workspacePath, branch)
	if err != nil {
		// 第二把没拿到时第一把必须归还，否则该任务的节点永久串行。
		if releaseTask != nil {
			releaseTask()
		}
		return nil, err
	}
	releaseOnce := sync.Once{}
	return func() {
		releaseOnce.Do(func() {
			releaseTree()
			if releaseTask != nil {
				releaseTask()
			}
		})
	}, nil
}
