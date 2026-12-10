package kanban

import (
	"context"
	"time"
)

// recheckRecoveredWorkflowRuns 对启动对账留下的 unknown 节点做持续只读核查。
//
// 边界：unknown 是「副作用可能已发生、无法确认」的终态证据，自动扫描既不能
// 重放（RequeueWorkflowNodeRun 只接受 queued/running），也不能扩权替用户决定。
// 所以这里只做两件事：
//   - 别的路径已经把节点/任务推进到可确认状态 → 清掉退避行；
//   - 仍未解决 → 记一次核查并拉长下一次间隔（持久化，重启不重置）。
//
// 这段扫描不写任务/Run/NodeRun，也不产生 Router 事件；写动作预算与授权边界不变。
func (s *Service) recheckRecoveredWorkflowRuns(ctx context.Context, rootID string, now time.Time) error {
	if s == nil {
		return nil
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return err
	}
	runIDs, err := store.ListWorkflowRunIDsWithUnknownNodes(ctx)
	if err != nil {
		return err
	}
	routerStore := NewRouterStore(store.db)
	checked := 0
	for _, runID := range runIDs {
		if checked >= routerProbePerTickLimit {
			break
		}
		run, err := store.WorkflowRunByID(ctx, runID)
		if err != nil || run == nil {
			continue
		}
		task, err := store.GetTask(ctx, run.TaskID)
		if err != nil {
			// 该 Run 不属于这个 root；store 是 root 作用域的，GetTask 会拒绝。
			continue
		}
		nodeRuns, err := store.ListWorkflowNodeRuns(ctx, run.ID)
		if err != nil {
			continue
		}
		resolvedRun := isTerminalStatus(task.Status) || task.Status == StatusPaused
		for _, nr := range nodeRuns {
			if checked >= routerProbePerTickLimit {
				break
			}
			key := routerProbeKeyUnknownNode(nr.ID)
			if state, ok := run.NodeStates[nr.NodeID]; ok && state != NodeRunUnknown {
				_ = routerStore.clearRouterProbe(ctx, rootID, key)
				continue
			}
			if nr.Status != NodeRunUnknown || resolvedRun {
				_ = routerStore.clearRouterProbe(ctx, rootID, key)
				continue
			}
			probe, due, err := routerStore.routerProbeDue(ctx, rootID, key, now)
			if err != nil {
				return err
			}
			if !due {
				continue
			}
			checked++
			// 读后复核：operator retry 或别的进程可能已把这一行推进到终态。
			fresh, err := store.WorkflowNodeRunByID(ctx, nr.ID)
			if err == nil && fresh.Status != NodeRunUnknown {
				_ = routerStore.clearRouterProbe(ctx, rootID, key)
				continue
			}
			probe.TaskID = run.TaskID
			probe.Kind = routerProbeKindUnknownNode
			probe.TargetRef = nr.ID
			if err := routerStore.recordRouterProbe(ctx, probe, now); err != nil {
				return err
			}
		}
	}
	return nil
}
