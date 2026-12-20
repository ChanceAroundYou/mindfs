package kanban

import (
	"context"
	"errors"
)

// retryPausedWorkflowNodes 为暂停打断的节点重开 attempt。
//
// 暂停沿用「停本轮 Run」的现场处理：在飞节点被打断、open 行取消、投影冻结。
// 恢复因此不能只唤醒 driver —— 取消行是终态，driver 不会自己重跑。这里按节点取
// 最新 attempt，只为 fail/unknown/cancelled 重开；waiting_user 是 agent 的提问，
// 必须留给用户回答，不能被 resume 吞掉。Loop 子行不在此处理（与 RetryWorkflowTask
// 同一口径，只重开顶层节点）。
func (s *Service) retryPausedWorkflowNodes(ctx context.Context, store *TaskStore, rootID, taskID, reason string) error {
	run, found, err := s.runflowForTask(ctx, store, taskID)
	if err != nil || !found || run == nil {
		return err
	}
	rows, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return err
	}
	latest := map[string]RunflowNode{}
	for _, row := range rows {
		if row.LoopPath != "" {
			continue
		}
		if old, ok := latest[row.NodeID]; !ok || row.Attempt > old.Attempt {
			latest[row.NodeID] = row
		}
	}
	for _, row := range latest {
		switch row.Status {
		case RunflowNodeFail, RunflowNodeUnknown, RunflowNodeCancelled:
		default:
			continue
		}
		if _, err := s.CreateWorkflowNodeAttempt(ctx, rootID, taskID, row.ID, reason); err != nil {
			// 同节点已有 open attempt 说明这一行不该再补；其余错误照常上抛。
			if errors.Is(err, ErrRunflowNodeNotActionable) {
				continue
			}
			return err
		}
	}
	// 有 run 行的节点上面已重开 attempt；剩下没有 run 行的节点（notify 等）状态仍停在
	// cancelled，投影会据此判整个任务 cancelled，把任务静默重新取消、driver 退出。
	// resume 的契约是恢复这一轮，所以这些遗留状态必须一并还原。
	// 重开 attempt 会推进 Run revision：还原无行节点状态前先重读，避免拿着
	// 旧 revision 撞 ErrRunConflict。
	fresh, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		return err
	}
	if _, err := store.RestoreNoRunCancelledNodeStates(ctx, fresh, latestKeys(latest), reason); err != nil {
		return err
	}
	return nil
}

// latestKeys 取已有 run 行的节点 id，供还原时跳过（它们由重开 attempt 处理）。
func latestKeys(latest map[string]RunflowNode) map[string]bool {
	skip := make(map[string]bool, len(latest))
	for id := range latest {
		skip[id] = true
	}
	return skip
}
