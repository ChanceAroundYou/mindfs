package kanban

// send_to_node / interrupt_node 的应用侧。两个动作都属于「Router 对下属节点的
// 处置权」，与 cancel/answer 分开成文件，避免 activity_route_apply.go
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
	return s.applyBoundSendToNode(ctx, decision, task, action, nil)
}

// Project control may only enqueue on the approved running execution. It
// must never take the task router's implicit retry or wake branches.
func (s *ActivityService) applyBoundSendToNode(ctx context.Context, decision *RouterDecision, task Task, action RouterAction, expected *RunflowNode) error {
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
	if expected != nil && (!rowFound || !sameRunningExecution(*expected, row)) {
		return ErrProjectActionSubmitConflict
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
	recovery := row.Status == RunflowNodePending && row.PendingReason == RunflowNodePendingReasonRecoveryRequired
	var sendRetrier ActivityNodeSessionRetrier
	switch {
	case row.Status == RunflowNodePending && workflowNodeAwaitingUser(row.PendingReason):
		return fmt.Errorf("send_to_node: node %s is waiting for the user; answer its pending Ask with the answer tool instead of sending a message", nodeID)
	case row.Status == RunflowNodeRunning || (row.Status == RunflowNodePending && !recovery):
	case row.Status == RunflowNodeFail || recovery:
		var ok bool
		sendRetrier, ok = s.nodeRetrier.(ActivityNodeSessionRetrier)
		if !ok || sendRetrier == nil {
			return fmt.Errorf("send_to_node: node %s is %s; retry requires node retrier, which is not configured", nodeID, row.Status)
		}
	case row.Status == RunflowNodeSuccess:
		return fmt.Errorf("send_to_node: node %s already succeeded; call router_resume_node with reopen=true before sending a new instruction", nodeID)
	case row.Status == RunflowNodeCancelled:
		return fmt.Errorf("send_to_node: node %s is cancelled; restore it with router_resume_node before sending", nodeID)
	case row.Status == RunflowNodeSkipped:
		return fmt.Errorf("send_to_node: node %s is skipped; verify the path and call router_resume_node before sending", nodeID)
	default:
		return fmt.Errorf("send_to_node: node %s is %s and cannot receive a message", nodeID, row.Status)
	}
	interrupt := action.Mode == "interrupt" && row.Status == RunflowNodeRunning
	if interrupt && s.nodeInterrupter == nil {
		return errors.New("send_to_node mode=interrupt is unavailable: node interrupter not configured")
	}
	plan := projectInterruptPlan{
		Decision: decision, Task: task, Action: action, Kind: string(RouterActionSendToNode),
		Body: body, Row: row, Interrupt: interrupt,
		Deliver: func(ctx context.Context, current RunflowNode) error {
			// ID 由决策 + seq 定死；外层账本已按同键去重，重放不会再次投递。
			_, err := s.tasks.deliverMessageToNodeSession(ctx, task.ID,
				"route-send:"+decision.ID+":"+strconv.Itoa(action.Seq), body, "router", current.ID, action.BoundSessionKey, expected)
			if err != nil {
				return fmt.Errorf("send to node: %w", err)
			}
			if current.Status == RunflowNodePending {
				if s.runResumer == nil {
					return errors.New("send_to_node: node pending but run resumer is not configured")
				}
				if err := s.runResumer.WakeRunflow(ctx, decision.RootID, task.ID, "send_to_node"); err != nil {
					return fmt.Errorf("send_to_node wake run: %w", err)
				}
			}
			return nil
		},
	}
	if sendRetrier != nil {
		plan.Retry = func(ctx context.Context) (RunflowNode, error) {
			newRow, err := sendRetrier.RetryFailedWorkflowNodeWithSession(ctx, decision.RootID, task.ID, row.ID, "router_send_to_node", RouterSessionModeContinue, action.BoundSessionKey)
			if err != nil {
				return RunflowNode{}, fmt.Errorf("send_to_node retry node %s: %w", nodeID, err)
			}
			return newRow, nil
		}
	}
	cbs := projectInterruptCallbacks{
		Interrupt: func(ictx context.Context) error {
			if err := s.nodeInterrupter.InterruptWorkflowNodeForRouter(ictx, decision.RootID, decision.TaskID, row.ID, cancelReasonOf(action)); err != nil {
				return fmt.Errorf("send_to_node interrupt node %s: %w", nodeID, err)
			}
			return nil
		},
	}
	_, err = s.executeProjectInterrupt(ctx, plan, cbs)
	return err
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
	row, err := s.tasks.RunflowNodeByID(ctx, runflowNodeID)
	if err != nil {
		return fmt.Errorf("interrupt node %s: %w", runflowNodeID, err)
	}
	plan := projectInterruptPlan{
		Decision: decision, Task: task, Action: action, Kind: string(RouterActionInterruptNode),
		Body: "", Row: row, Interrupt: true,
	}
	cbs := projectInterruptCallbacks{
		Interrupt: func(ictx context.Context) error {
			if err := s.nodeInterrupter.InterruptWorkflowNodeForRouter(ictx, decision.RootID, decision.TaskID, runflowNodeID, cancelReasonOf(action)); err != nil {
				return fmt.Errorf("interrupt node %s: %w", runflowNodeID, err)
			}
			return nil
		},
	}
	outcome, err := s.executeProjectInterrupt(ctx, plan, cbs)
	if err != nil {
		return err
	}
	if !outcome.Interrupted {
		return nil
	}
	return s.noteInterrupt(ctx, decision, task, action, "节点 "+row.NodeID)
}

// noteInterrupt 落一条用户可见的打断说明。必须说话：打断不改节点状态，
// 用户看不到任何界面变化，没有这句话就会以为什么都没发生。
func (s *ActivityService) noteInterrupt(ctx context.Context, decision *RouterDecision, task Task, action RouterAction, target string) error {
	body := "已打断" + target + "的当前回合，节点仍在运行"
	if reason := cancelReasonOf(action); reason != "" {
		body += "：" + reason
	}
	_, err := s.applyVisibleSystemNote(ctx, routerNote{
		ID:     "route-interrupt:" + decision.ID + ":" + strconv.Itoa(action.Seq),
		TaskID: decision.TaskID,
		Body:   body,
		Class:  ActivityClassDiagnostic,
	})
	return err
}
