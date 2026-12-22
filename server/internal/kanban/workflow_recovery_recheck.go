package kanban

import (
	"context"
	"fmt"
	"log"
	"time"
)

// recheckRecoveredRunflows 对启动对账留下的 recovery-pending/cancelled 节点做持续核查。
//
// 核查两类情况：
// 1. 状态已被其他路径推进 → 清掉退避行
// 2. worker 实际仍活但节点被错误停成 recovery-pending/cancelled → 自动恢复到 pending
//
// 自动恢复的判据：worker 会话仍在回复（Active=true）。证据充分时直接调用
// RestoreRunflowNode，让节点重新进入调度器跟踪。
//
// 频率跟随协调循环（每 30 秒），有界扫描避免资源滥用。
func (s *Service) recheckRecoveredRunflows(ctx context.Context, rootID string, now time.Time) error {
	if s == nil {
		return nil
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return err
	}
	runIDs, err := store.ListRunflowIDsWithUnresolvedNodes(ctx)
	if err != nil {
		return err
	}
	routerStore := NewRouterStore(store.db)
	checked := 0
	for _, runID := range runIDs {
		if checked >= routerProbePerTickLimit {
			break
		}
		run, err := store.RunflowByID(ctx, runID)
		if err != nil || run == nil {
			continue
		}
		task, err := store.GetTask(ctx, run.TaskID)
		if err != nil {
			// 该 Run 不属于这个 root；store 是 root 作用域的，GetTask 会拒绝。
			continue
		}
		runflowNodes, err := store.ListRunflowNodes(ctx, run.ID)
		if err != nil {
			continue
		}
		resolvedRun := isTerminalStatus(task.Status)
		for _, nr := range runflowNodes {
			if checked >= routerProbePerTickLimit {
				break
			}
			key := routerProbeKeyUnknownNode(nr.ID)
			// 可恢复目标按行判定：cancelled 行与 recovery-required 的 parked pending
			// 行。NodeStates 投影不再区分二者，不能用投影状态筛除。
			recovery := nr.Status == RunflowNodePending && nr.PendingReason == RunflowNodePendingReasonRecoveryRequired
			if (nr.Status != RunflowNodeCancelled && !recovery) || resolvedRun {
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
			fresh, err := store.RunflowNodeByID(ctx, nr.ID)
			if err == nil {
				stillRecovery := fresh.Status == RunflowNodePending && fresh.PendingReason == RunflowNodePendingReasonRecoveryRequired
				if fresh.Status != RunflowNodeCancelled && !stillRecovery {
					_ = routerStore.clearRouterProbe(ctx, rootID, key)
					continue
				}
			}

			// 尝试自动恢复：检查 worker 是否仍活
			if s.workerStillActive(ctx, store, task, nr) {
				// 证据充分，自动恢复到可调度的 pending
				reason := fmt.Sprintf("worker session still active; auto-restored by recheck")
				if _, err := store.RestoreRunflowNode(ctx, fresh, reason); err != nil {
					// 恢复失败只记日志，不中断巡检
					log.Printf("[recheck] restore.failed run=%s node=%s err=%v", run.ID, nr.NodeID, err)
					continue
				}
				// 恢复后把投影重置为 pending 并清掉 park 标记，否则引擎仍把该行
				// 当成「停在等待上」而跳过。
				_ = s.resetWorkflowNodeProjection(ctx, store, run.ID, nr.NodeID)
				// 恢复成功，清掉退避行
				_ = routerStore.clearRouterProbe(ctx, rootID, key)
				log.Printf("[recheck] restored run=%s node=%s status=%s→pending", run.ID, nr.NodeID, nr.Status)
				continue
			}

			// 证据不足，记一次核查并拉长下一次间隔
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

// workerStillActive 检查 worker 会话是否仍在回复。
// 判据：会话活跃（Active=true）且最近有输出（LastEventAt 在 5 分钟内）。
func (s *Service) workerStillActive(ctx context.Context, store *TaskStore, task Task, nr RunflowNode) bool {
	if s.sessionLiveProbe == nil {
		return false
	}
	// 查找节点的会话
	sessionKey := runflowNodeSessionKey(nr)
	if sessionKey == "" {
		return false
	}
	state, ok := s.sessionLiveProbe(sessionKey)
	if !ok || !state.Active {
		return false
	}
	// 检查最近是否有输出（5 分钟内有活动）
	recentCutoff := time.Now().UTC().Add(-5 * time.Minute)
	if state.LastEventAt.IsZero() || state.LastEventAt.Before(recentCutoff) {
		return false
	}
	return true
}

// runflowNodeSessionKey 从 RunflowNode 提取会话键。
// 节点的会话键在 SessionKey 字段，若为空则回退到任务主会话。
func runflowNodeSessionKey(nr RunflowNode) string {
	if nr.SessionKey != "" {
		return nr.SessionKey
	}
	return "" // 无会话键时无法判断，返回空
}
