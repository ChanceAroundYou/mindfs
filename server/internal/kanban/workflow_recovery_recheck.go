package kanban

import (
	"context"
	"time"
)

// 会话活跃只能阻止重发。巡检保留原执行身份，收尾由原 runner 回调负责。
// 旧版巡检已升代的行不能再当作未发送，先隔离，再按通常的未决节点退避。
func (s *Service) recheckRecoveredRunflows(ctx context.Context, rootID string, now time.Time) error {
	if s == nil {
		return nil
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return err
	}
	if err := s.recheckLiveExecutions(ctx, rootID, store); err != nil {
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
		if err != nil || task.RunflowID != run.ID {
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
			if !resolvedRun && legacyAutoRestored(nr) {
				checked++
				if _, err := s.parkLegacyRestore(ctx, store, run, nr); err != nil {
					return err
				}
				continue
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

// 旧版巡检恢复和启动重排留下的原因。只用于隔离，不能据此认定执行结果。
const (
	legacyAutoRestoreReason = "worker session still active; auto-restored by recheck"
	legacyNoWriteReason     = "startup_no_write_evidence"
	legacyResumableReason   = "startup_session_resumable"
)

func legacyAutoRestored(n RunflowNode) bool {
	switch n.Output["reason"] {
	case legacyAutoRestoreReason, legacyNoWriteReason, legacyResumableReason:
		return n.Status == RunflowNodePending && n.PendingReason == "" && n.StartedAt.IsZero() &&
			n.FinishedAt.IsZero() && !workflowNodeParked(n.Output)
	}
	return false
}

func (s *Service) parkLegacyRestore(ctx context.Context, store *TaskStore, run *Runflow, n RunflowNode) (bool, error) {
	changed, err := store.MarkRunflowNodeRecoveryPending(ctx, n, "legacy_auto_restore_original_result_unknown")
	if err != nil || !changed || n.LoopPath != "" {
		return changed, err
	}
	fresh, err := store.RunflowNodeByID(ctx, n.ID)
	if err != nil {
		return true, err
	}
	if fresh.ExecutionGen != n.ExecutionGen || fresh.PendingReason != RunflowNodePendingReasonRecoveryRequired {
		return true, nil
	}
	_, err = s.saveWorkflowNodeProjection(ctx, store, run, fresh, fresh.Status, fresh.Output)
	return true, err
}
