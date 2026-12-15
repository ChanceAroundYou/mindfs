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
	run, found, err := s.workflowRunForTask(ctx, store, taskID)
	if err != nil || !found || run == nil {
		return err
	}
	rows, err := store.ListWorkflowNodeRuns(ctx, run.ID)
	if err != nil {
		return err
	}
	latest := map[string]NodeRun{}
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
		case NodeRunFail, NodeRunUnknown, NodeRunCancelled:
		default:
			continue
		}
		if _, err := s.CreateWorkflowNodeAttempt(ctx, rootID, taskID, row.ID, reason); err != nil {
			// 同节点已有 open attempt 说明这一行不该再补；其余错误照常上抛。
			if errors.Is(err, ErrWorkflowNodeRunNotActionable) {
				continue
			}
			return err
		}
	}
	return nil
}
