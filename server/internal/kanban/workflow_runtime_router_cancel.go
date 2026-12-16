package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Router 的取消三档（2026-11-21 用户裁定「解禁 cancel」）。最小够用原则：
// 能停一个节点就不停整轮，能停一轮就不取消任务。三者都保留现场 —— worktree、
// 会话、节点尝试记录与输出一律不删。

// CancelWorkflowNodeForRouter 取消单个节点。节点行落 cancelled 后唤醒 driver，
// 让下游按跳过语义收敛；任务状态不因此进入终态。
func (s *Service) CancelWorkflowNodeForRouter(ctx context.Context, rootID, taskID, nodeRunID, reason string) error {
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if isTerminalStatus(task.Status) {
		return fmt.Errorf("%w: task is %s", ErrWorkflowNodeRunNotActionable, task.Status)
	}
	nr, err := store.WorkflowNodeRunByID(ctx, nodeRunID)
	if err != nil {
		return fmt.Errorf("load node run %s: %w", nodeRunID, err)
	}
	run, found, err := s.workflowRunForTask(ctx, store, task.ID)
	if err != nil {
		return err
	}
	if !found || run.ID != nr.RunID {
		return fmt.Errorf("%w: node run %s does not belong to the task's current run", ErrWorkflowNodeRunNotActionable, nodeRunID)
	}
	switch nr.Status {
	case NodeRunSuccess, NodeRunFail, NodeRunCancelled, NodeRunSkipped:
		// 已经收敛的行：取消是幂等的，不重写尝试记录。
		return nil
	case NodeRunWaitingUser:
		// 用户在等这条节点给答复/审批：不能替用户取消。
		return fmt.Errorf("%w: node %s is waiting for the user", ErrWorkflowNodeRunNotActionable, nr.NodeID)
	}
	s.interruptWorkflowNodeRuns(ctx, rootID, []NodeRun{nr})
	// 与合并收尾共用锁：agent 已返回、正在 merge 的行不能被改成 cancelled。
	unlock := s.lockWorkflowNodeFinish(nr.ID)
	changed, cerr := s.cancelWorkflowNodeRunProjected(ctx, store, run, nr, reason)
	unlock()
	if cerr != nil {
		return cerr
	}
	if changed {
		// Router 自己收进程：这条路径不走 cancelOpenWorkflowNodeRuns，不接上就
		// 只有打断回合、进程继续活着 —— router_cancel_node 在 #22 场景里正是那个
		// 「停了但没停掉」的入口。范围判断与整轮取消共用同一个口径。
		s.terminateWorkflowNodeRuns(ctx, rootID, store, run.ID, []NodeRun{nr})
		if err := store.AddEvent(ctx, TaskEvent{
			ID: newID("event"), TaskID: task.ID, Type: "node_cancelled_by_router",
			Payload: eventPayload(map[string]any{
				"node_id": nr.NodeID, "node_run_id": nr.ID, "reason": strings.TrimSpace(reason),
			}),
			CreatedAt: time.Now().UTC(),
		}); err != nil {
			return err
		}
		// driver 可能正空闲等下一拍；唤醒后它按新投影决定下游 skip/join。
		if err := s.WakeWorkflowRun(ctx, rootID, task.ID, "router_cancel_node"); err != nil {
			return err
		}
	}
	s.broadcastTask(ctx, store, task.ID)
	return nil
}

// InterruptWorkflowNodeForRouter 只打断一个在跑节点的当前回合：行仍是 running、
// 进程仍活着、worktree 与会话都不动。
//
// 与 CancelWorkflowNodeForRouter 的分工：取消是「这一格不要了」——打断 + 终止进程
// + 落 cancelled，下游按跳过收敛；打断是「这一回合方向不对，先停手」——节点留在
// running，Router 随后可以读会话、发消息、改状态或重试。此前只有取消这一档，
// Router 想让一条跑偏的 lane 停下来就只能把它判死。
//
// 打断不保证节点随后收敛成什么：SDK 收到中断后可能返回 result、可能报错、也可能
// 什么都不返回（那种情况行会落 unknown）。这是如实结果，不在这里替它下结论。
func (s *Service) InterruptWorkflowNodeForRouter(ctx context.Context, rootID, taskID, nodeRunID, reason string) error {
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if isTerminalStatus(task.Status) {
		return fmt.Errorf("%w: task is %s", ErrWorkflowNodeRunNotActionable, task.Status)
	}
	nr, err := store.WorkflowNodeRunByID(ctx, nodeRunID)
	if err != nil {
		return fmt.Errorf("load node run %s: %w", nodeRunID, err)
	}
	run, found, err := s.workflowRunForTask(ctx, store, task.ID)
	if err != nil {
		return err
	}
	if !found || run.ID != nr.RunID {
		return fmt.Errorf("%w: node run %s does not belong to the task's current run", ErrWorkflowNodeRunNotActionable, nodeRunID)
	}
	if nr.Status != NodeRunRunning {
		return fmt.Errorf("%w: node %s is %s; only a running node has a live turn to interrupt", ErrWorkflowNodeRunNotActionable, nr.NodeID, nr.Status)
	}
	if strings.TrimSpace(nr.SessionKey) == "" {
		return fmt.Errorf("%w: node %s has no session yet, there is no turn to interrupt", ErrWorkflowNodeRunNotActionable, nr.NodeID)
	}
	s.interruptWorkflowNodeRuns(ctx, rootID, []NodeRun{nr})
	if err := store.AddEvent(ctx, TaskEvent{
		ID: newID("event"), TaskID: task.ID, Type: "node_interrupted_by_router",
		Payload: eventPayload(map[string]any{
			"node_id": nr.NodeID, "node_run_id": nr.ID, "reason": strings.TrimSpace(reason),
		}),
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		return err
	}
	s.broadcastTask(ctx, store, task.ID)
	return nil
}

// cancelWorkflowNodeRunProjected 把节点取消写成「行 + 投影」一笔事务。投影可能
// 正被其它节点的推进改写，冲突时重载这一轮再试。
func (s *Service) cancelWorkflowNodeRunProjected(ctx context.Context, store *TaskStore, run *WorkflowRun, nr NodeRun, reason string) (bool, error) {
	for attempt := 0; attempt < 5; attempt++ {
		changed, err := store.CancelWorkflowNodeRunProjected(ctx, run, nr, reason)
		if !errors.Is(err, ErrRunConflict) {
			return changed, err
		}
		fresh, err := store.WorkflowRunByID(ctx, run.ID)
		if err != nil {
			return false, err
		}
		run = fresh
	}
	return false, ErrRunConflict
}

// CancelWorkflowRunForRouter 停掉这一轮 Run，但把任务放回 waiting_user 交给用户；
// 取消任务本身是另一档（CancelTaskForRouter）。
func (s *Service) CancelWorkflowRunForRouter(ctx context.Context, rootID, taskID, reason string) error {
	return s.stopWorkflowRunToWaitingUser(ctx, rootID, taskID, reason, "run_cancelled_by_router")
}

// stopWorkflowRunToWaitingUser 是「停掉这一轮 Run、任务回待处理」的入口；
// 现场处理统一走 stopWorkflowRun，只由最后的任务头状态区分暂停与终止。
func (s *Service) stopWorkflowRunToWaitingUser(ctx context.Context, rootID, taskID, reason, eventType string) error {
	return s.stopWorkflowRun(ctx, rootID, taskID, reason, eventType, StatusWaitingUser, true)
}

// PauseWorkflowRunForRouter 是 cancel_run 的新语义：停活不取消任务，落 paused。
// 旧动作名保留一版，行为与人工暂停一致。
func (s *Service) PauseWorkflowRunForRouter(ctx context.Context, rootID, taskID, reason string) error {
	return s.PauseWorkflowRun(ctx, rootID, taskID, reason)
}

// stopWorkflowRun 是「停掉这一轮 Run」的唯一实现：节点回合一并打断、driver
// 停摆、投影冻结成 cancelled，最后由 finalStatus 决定任务头（暂停= paused，
// 终止/旧 cancel_run= waiting_user）。
func (s *Service) stopWorkflowRun(ctx context.Context, rootID, taskID, reason, eventType, finalStatus string, includeWaitingUser bool) error {
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if isTerminalStatus(task.Status) {
		return fmt.Errorf("%w: task is %s", ErrWorkflowNodeRunNotActionable, task.Status)
	}
	run, found, err := s.workflowRunForTask(ctx, store, task.ID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: task has no workflow run", ErrWorkflowNodeRunNotActionable)
	}
	if err := s.cancelOpenWorkflowNodeRuns(ctx, rootID, store, run.ID, reason); err != nil {
		return err
	}
	s.stopWorkflowDriver(rootID, task.ID)
	// 取消 driver 之后再扫一次：窗口内刚提交的 claim 也必须停在 open 时被取消。
	if err := s.cancelOpenWorkflowNodeRuns(ctx, rootID, store, run.ID, reason); err != nil {
		return err
	}
	if err := s.projectRunCancelled(ctx, store, run.ID, reason); err != nil {
		return err
	}
	if _, err := s.setTaskStatus(ctx, rootID, task.ID, finalStatus, eventType, reason, false); err != nil {
		return err
	}
	// 投影写回之后再读一次，settleWorkflowReply 才会看到「全部终态」。
	if fresh, ok, err := s.workflowRunForTask(ctx, store, task.ID); err == nil && ok {
		run = fresh
	}
	s.settleWorkflowReply(ctx, store, run)
	_ = store.BlockWorkflowCommentQueue(ctx, task.ID)
	s.broadcastTask(ctx, store, task.ID)
	return nil
}

// CancelTaskForRouter 把任务收成 cancelled（终态），沿用人工取消的同一条路径。
func (s *Service) CancelTaskForRouter(ctx context.Context, rootID, taskID, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return errors.New("cancel_task reason required")
	}
	// Service.Cancel 对终态任务是幂等的（返回详情、不报错）；监管这一侧要明确
	// 拒绝 —— 已收尾的任务没有可取消的东西，静默成功会让 Router 误以为收了尾。
	_, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if isTerminalStatus(task.Status) {
		return fmt.Errorf("%w: task is %s", ErrWorkflowNodeRunNotActionable, task.Status)
	}
	_, err = s.Cancel(ctx, MoveInput{RootID: rootID, TaskID: taskID, Reason: reason})
	return err
}

// RestoreWorkflowNodeForRouter 恢复已取消/未知的节点到可追踪状态（queued）。
// 用于运维/Router 修正：节点被标为 cancelled/unknown 但 worker 实际仍在运行或可以重试。
// 只允许从 cancelled/unknown 恢复，不能从 success/fail/skipped 恢复。
func (s *Service) RestoreWorkflowNodeForRouter(ctx context.Context, rootID, taskID, nodeRunID, reason string) error {
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if isTerminalStatus(task.Status) {
		return fmt.Errorf("%w: task is %s", ErrWorkflowNodeRunNotActionable, task.Status)
	}
	nr, err := store.WorkflowNodeRunByID(ctx, nodeRunID)
	if err != nil {
		return fmt.Errorf("load node run %s: %w", nodeRunID, err)
	}
	run, found, err := s.workflowRunForTask(ctx, store, task.ID)
	if err != nil {
		return err
	}
	if !found || run.ID != nr.RunID {
		return fmt.Errorf("%w: node run %s does not belong to the task's current run", ErrWorkflowNodeRunNotActionable, nodeRunID)
	}
	switch nr.Status {
	case NodeRunCancelled, NodeRunUnknown:
		// 允许恢复
	case NodeRunSuccess, NodeRunFail, NodeRunSkipped:
		return fmt.Errorf("%w: cannot restore node %s from terminal status %s", ErrWorkflowNodeRunNotActionable, nr.NodeID, nr.Status)
	}
	changed, cerr := store.RestoreWorkflowNodeRun(ctx, nr, reason)
	if cerr != nil {
		return cerr
	}
	if changed {
		s.WakeWorkflowRun(ctx, rootID, task.ID, "router_restore_node")
	}
	return nil
}
