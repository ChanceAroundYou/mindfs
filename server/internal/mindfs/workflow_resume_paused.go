package mindfs

import (
	"context"
	"errors"
)

// retryPausedWorkflowNodes resumes execution for nodes interrupted by a stop.
//
// 停止沿用「停本轮 Run」的现场处理：在飞节点被打断、open 行取消、投影冻结。
// 恢复因此不能只唤醒 driver —— 取消行是终态，driver 不会自己重跑。这里按节点取
// 当前行，只为 fail/cancelled/recovery-pending 重排（workflowNodeRetryable）；
// 等用户答复/审批的 parked 行必须留给用户，不能被 resume 吞掉。Loop 子行不在此
// 处理（与 RetryWorkflowTask 同一口径，只重开顶层节点）。
func (s *Service) retryPausedWorkflowNodes(ctx context.Context, store *TaskStore, rootID, taskID, reason string, run *Runflow, transitionCtx context.Context) error {
	if run == nil {
		return ErrProjectActionSubmitUnknown
	}
	if _, ok := transitionCtx.Value(projectTransitionKey{}).(projectTransition); ok {
		ctx = context.WithValue(ctx, projectTransitionRunKey{}, run.ID)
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
		if _, ok := latest[row.NodeID]; !ok {
			latest[row.NodeID] = row
		}
	}
	for _, row := range latest {
		if !workflowNodeRetryable(row) {
			continue
		}
		if _, err := s.RetryWorkflowNode(ctx, rootID, taskID, row.ID, reason); err != nil {
			// 同节点已有 open 执行说明这一行不该再补；其余错误照常上抛。
			if errors.Is(err, ErrRunflowNodeNotActionable) {
				continue
			}
			return err
		}
	}
	// 有 run 行的节点上面已重排；剩下没有 run 行的节点（notify 等）状态仍停在
	// cancelled，投影会据此判整个任务 cancelled，把任务静默重新取消、driver 退出。
	// resume 的契约是恢复这一轮，所以这些遗留状态必须一并还原。
	// 重排会推进 Run revision：还原无行节点状态前先重读，避免拿着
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

// latestKeys 取已有 run 行的节点 id，供还原时跳过（它们由就地重排处理）。
func latestKeys(latest map[string]RunflowNode) map[string]bool {
	skip := make(map[string]bool, len(latest))
	for id := range latest {
		skip[id] = true
	}
	return skip
}
