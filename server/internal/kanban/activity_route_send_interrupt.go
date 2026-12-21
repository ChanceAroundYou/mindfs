package kanban

// send_to_node / interrupt_node 的应用侧。两个动作都属于「Router 对下属节点的
// 处置权」，与 cancel/answer/deliver 分开成文件，避免 activity_route_apply.go
// 顶到 500 行硬线。

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// applyRouteSendToNode 按目标节点当前的真实状态处理 Router 写给节点的话：
// running 排队（mode=interrupt 先打断当前回合）、pending 入队并唤醒；
// fail/recovery-required 沿原会话重试后入队；success/cancelled 等给出明确
// 修复路径，而不是假装送达。
func (s *ActivityService) applyRouteSendToNode(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	action RouterAction,
) error {
	body := strings.TrimSpace(action.Body)
	if body == "" {
		return errors.New("send_to_node body required")
	}
	run, err := s.tasks.RunflowForTask(ctx, task.ID)
	if err != nil {
		return fmt.Errorf("send_to_node: task has no workflow run: %w", err)
	}
	runflowNodeID := strings.TrimSpace(action.RunflowNodeID)
	nodeID := strings.TrimSpace(action.NodeID)
	row, rowFound, err := resolveSendToRunflowNode(ctx, s.tasks, run.ID, runflowNodeID, nodeID)
	if err != nil {
		return err
	}
	if !rowFound && nodeID == "" {
		return fmt.Errorf("send_to_node: node_run_id %q has no row in run %s", runflowNodeID, run.ID)
	}
	if nodeID == "" {
		nodeID = row.NodeID
	}
	graphNode, ok := run.Graph.node(nodeID)
	if !ok {
		return fmt.Errorf("send_to_node: node %s is not in run %s", nodeID, run.ID)
	}
	if graphNode.Kind != NodeKindAgent {
		return fmt.Errorf("send_to_node cannot reach %s: a %s node has no agent session", nodeID, graphNode.Kind)
	}
	if !rowFound {
		return fmt.Errorf("send_to_node: node %s has no attempt yet; start or resume the node first", nodeID)
	}
	if action.Mode == "interrupt" && row.Status == RunflowNodeRunning {
		if s.nodeInterrupter == nil {
			return errors.New("send_to_node mode=interrupt is unavailable: node interrupter not configured")
		}
		if err := s.nodeInterrupter.InterruptWorkflowNodeForRouter(ctx, decision.RootID, decision.TaskID, row.ID, cancelReasonOf(action)); err != nil {
			return fmt.Errorf("send_to_node interrupt node %s: %w", nodeID, err)
		}
	}
	recovery := row.Status == RunflowNodePending && row.PendingReason == RunflowNodePendingReasonRecoveryRequired
	switch {
	case row.Status == RunflowNodePending && workflowNodeAwaitingUser(row.PendingReason):
		return fmt.Errorf("send_to_node: node %s is waiting for the user; answer its pending Ask with the answer tool instead of sending a message", nodeID)
	case row.Status == RunflowNodeRunning || (row.Status == RunflowNodePending && !recovery):
		// 这些状态可直接绑定：running 立即进会话队列；pending 先排队，
		// 等节点启动拿到会话后由正常投递路径消费。
	case row.Status == RunflowNodeFail || recovery:
		retrier, ok := s.nodeRetrier.(ActivityNodeSessionRetrier)
		if !ok || retrier == nil {
			return fmt.Errorf("send_to_node: node %s is %s; retry requires node retrier, which is not configured", nodeID, row.Status)
		}
		newRow, err := retrier.RetryFailedWorkflowNodeWithSession(ctx, decision.RootID, task.ID, row.ID, "router_send_to_node", RouterSessionModeContinue, action.BoundSessionKey)
		if err != nil {
			return fmt.Errorf("send_to_node retry node %s: %w", nodeID, err)
		}
		row = newRow
	case row.Status == RunflowNodeSuccess:
		return fmt.Errorf("send_to_node: node %s already succeeded; call router_resume_node with reopen=true before sending a new instruction", nodeID)
	case row.Status == RunflowNodeCancelled:
		return fmt.Errorf("send_to_node: node %s is cancelled; restore it with router_resume_node before sending", nodeID)
	case row.Status == RunflowNodeSkipped:
		return fmt.Errorf("send_to_node: node %s is skipped; verify the path and call router_resume_node before sending", nodeID)
	default:
		return fmt.Errorf("send_to_node: node %s is %s and cannot receive a message", nodeID, row.Status)
	}
	// ID 由决策 + seq 定死：动作被重放时落回同一行，不会给节点连发两遍同样的话。
	act, err := s.tasks.AppendTaskActivity(ctx, TaskActivity{
		ID:     "route-send:" + decision.ID + ":" + strconv.Itoa(action.Seq),
		TaskID: task.ID, RootID: task.RootID,
		Type: ActivityTypeSystemEvent, Author: "router", Role: "system",
		Status: ActivityStatusCompleted, Body: body, RunID: run.ID, RunflowNodeID: row.ID,
	})
	if err != nil {
		return err
	}
	created := act
	req, err := s.tasks.DeliverActivityToRunflowNodeSession(ctx, task.ID, act.ID, row.ID, action.BoundSessionKey)
	if err != nil {
		return fmt.Errorf("send to node: %w", err)
	}
	if row.Status == RunflowNodePending {
		if s.runResumer == nil {
			return errors.New("send_to_node: node pending but run resumer is not configured")
		}
		if err := s.runResumer.WakeRunflow(ctx, decision.RootID, task.ID, "send_to_node"); err != nil {
			return fmt.Errorf("send_to_node wake run: %w", err)
		}
	}
	// 节点忙时保留队列；steer 没有稳定接收回执，不能再旁路发送。
	s.broadcastUpdated(&created, map[string]any{"node_id": req.RunflowNodeID, "session_key": req.SessionKey})
	return nil
}

func resolveSendToRunflowNode(ctx context.Context, store *TaskStore, runID, runflowNodeID, nodeID string) (RunflowNode, bool, error) {
	rows, err := store.ListRunflowNodes(ctx, runID)
	if err != nil {
		return RunflowNode{}, false, err
	}
	if runflowNodeID != "" {
		for _, r := range rows {
			if r.ID == runflowNodeID {
				if nodeID != "" && r.NodeID != nodeID {
					return RunflowNode{}, false, fmt.Errorf("send_to_node: node_run_id %s belongs to node %s, not %s", runflowNodeID, r.NodeID, nodeID)
				}
				return r, true, nil
			}
		}
		return RunflowNode{}, false, nil
	}
	latest := workflowLatestTopLevelRunflowNodes(rows)[nodeID]
	if latest.ID != "" {
		return latest, true, nil
	}
	var best RunflowNode
	for _, r := range rows {
		if r.NodeID == nodeID && best.ID == "" {
			best = r
		}
	}
	return best, best.ID != "", nil
}

// applyRouteInterruptNode 只打断在跑节点的当前回合：行留 running、进程不杀。
// 要连进程一起收掉是 cancel_node，两者不互相替代。
func (s *ActivityService) applyRouteInterruptNode(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	action RouterAction,
) error {
	if s.nodeInterrupter == nil {
		return errors.New("interrupt_node is not available: node interrupter not configured")
	}
	runflowNodeID := strings.TrimSpace(action.RunflowNodeID)
	if runflowNodeID == "" {
		return errors.New("interrupt_node: node_run_id required")
	}
	nodeID := strings.TrimSpace(action.Reason)
	if err := s.nodeInterrupter.InterruptWorkflowNodeForRouter(ctx, decision.RootID, decision.TaskID, runflowNodeID, cancelReasonOf(action)); err != nil {
		return fmt.Errorf("interrupt node %s: %w", runflowNodeID, err)
	}
	return s.noteInterrupt(ctx, decision, task, action, "节点 "+nodeID)
}

// noteInterrupt 落一条用户可见的打断回执。必须说话：打断不改节点状态，
// 用户看不到任何界面变化，没有这句话就会以为什么都没发生。
func (s *ActivityService) noteInterrupt(ctx context.Context, decision *RouterDecision, task Task, action RouterAction, target string) error {
	body := "已打断" + target + "的当前回合，节点仍在运行"
	if reason := cancelReasonOf(action); reason != "" {
		body += "：" + reason
	}
	activity := &TaskActivity{
		ID:     "route-interrupt:" + decision.ID + ":" + strconv.Itoa(action.Seq),
		TaskID: decision.TaskID, RootID: task.RootID,
		Type: ActivityTypeAttention, Author: "system", Role: "system",
		Status: ActivityStatusCompleted,
		Class:  ActivityClassDiagnostic,
		Body:   body,
	}
	_, err := s.applyVisibleSystemRow(ctx, activity)
	return err
}
