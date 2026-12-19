package kanban

import (
	"context"
	"fmt"
	"strings"
)

// settableNodeStatuses 是 Router 能把一个节点定到的目标状态。
// 不含 running：running 由 driver 在真的拉起 attempt 时写，不是能「设定」的东西。
var settableNodeStatuses = map[string]bool{
	NodeRunQueued:  true,
	NodeRunSuccess: true,
	NodeRunFail:    true,
	NodeRunSkipped: true,
}

// SetNodeStatusForRouter 消除节点上的临时状态。
//
// 为什么这个动词要和 restore_node 并存：restore 只有一条出路（回到 queued 重排）。
// 但 unknown 的真相常常是「活已经干完了，只是服务重启没记下结论」—— 那时正确动作
// 是定成 success 并让下游继续，而不是再跑一遍。用户要的正是这个：
// unknown 是需要被消除的临时状态，Router 读清会话后把它变成运行/结束/错误。
//
// 「已收尾但结论没被核对过」那一档（unverified）也走这里：节点状态本来就是 success，
// 缺的是核对，于是这一支不改状态、只清 unverified（见 ConfirmWorkflowNodeRunVerified）。
// 此前它不在可定论集合里，Router 对这条缺口一个动作都做不了。
//
// 证据要求：reason 必填且要写清「读到了什么」，落进 node_status_set 事件的
// from/to/reason。系统自己记录机器事实（前状态、attempt、时间），不要求 Router
// 复述这些。
func (s *Service) SetNodeStatusForRouter(ctx context.Context, rootID, taskID, nodeRunID, status, reason string) error {
	status = strings.TrimSpace(status)
	if !settableNodeStatuses[status] {
		return fmt.Errorf("%w: %q is not a status a node can be set to (queued|success|fail|skipped)",
			ErrWorkflowNodeRunNotActionable, status)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return fmt.Errorf("%w: set_node_status requires a reason saying what the session actually shows",
			ErrWorkflowNodeRunNotActionable)
	}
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
	// 活的节点不改：queued/running/waiting_user 各有一个语义明确的动词
	// （requeue / cancel / answer）。这里只消除临时与异常状态。
	unverified, _ := nr.Output["unverified"].(bool)
	settled := nr.Status == NodeRunSuccess || nr.Status == NodeRunSkipped
	if nr.Status != NodeRunCancelled && nr.Status != NodeRunUnknown && nr.Status != NodeRunFail && !settled {
		return fmt.Errorf("%w: node %s is %s; only cancelled/unknown/fail can be resolved (use requeue/cancel/answer for live nodes)",
			ErrWorkflowNodeRunNotActionable, nr.NodeID, nr.Status)
	}
	if settled {
		// 已收尾的节点只有「结论没被核对过」这一档可动，且只能定到结论态。
		// 这不是改状态 —— 状态一直是 success —— 而是把 unverified 清掉，
		// 让完成契约把它当证据（此前这一档 Router 一个动作都没有）。
		if !unverified {
			return fmt.Errorf("%w: node %s is already %s with a verified conclusion", ErrWorkflowNodeRunNotActionable, nr.NodeID, nr.Status)
		}
		if status != NodeRunSuccess && status != NodeRunSkipped {
			return fmt.Errorf("%w: node %s ran successfully; %q cannot be settled onto %s —— 活没干完就 router_resume_node 补做",
				ErrWorkflowNodeRunNotActionable, nr.NodeID, status, status)
		}
		changed, cerr := store.ConfirmWorkflowNodeRunVerified(ctx, nr, reason)
		if cerr != nil {
			return cerr
		}
		if !changed {
			return fmt.Errorf("%w: node %s changed under us (now %s)", ErrWorkflowNodeRunNotActionable, nr.NodeID, nr.Status)
		}
		return nil
	}
	if nr.Status == status {
		return fmt.Errorf("%w: node %s is already %s", ErrWorkflowNodeRunNotActionable, nr.NodeID, status)
	}
	changed, cerr := store.SetWorkflowNodeRunStatus(ctx, nr, status, reason)
	if cerr != nil {
		return cerr
	}
	if !changed {
		return fmt.Errorf("%w: node %s changed under us (now %s)", ErrWorkflowNodeRunNotActionable, nr.NodeID, nr.Status)
	}
	// 定成 queued 要唤醒 driver 重排；定成 success 也要唤醒 —— 下游节点能不能
	// 继续，取决于 driver 重新算一遍依赖，而不是这次写入本身。
	s.WakeWorkflowRun(ctx, rootID, task.ID, "router_set_node_status")
	return nil
}