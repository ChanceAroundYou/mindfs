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

// applyRouteSendToNode 把 Router 自己写的话送进某个在跑节点的会话。
//
// 与 deliver 的关键差别是**正文来源**：deliver 投的是来源用户留言的正文
// （DeliverActivityToActiveNodes 读的是 a.body），工具里的 body 参数从来没被用上；
// 而 Router 自己发起的回合（巡检、运行期事件）根本没有来源留言，userAct 为 nil，
// deliver 直接报错。于是 Router 只能转述用户的话、不能说自己的话。这里把动作
// 携带的 body 落成一条 router 署名的活动，再绑定投进目标会话。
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
	nodeRunID := strings.TrimSpace(action.NodeRunID)
	if nodeRunID == "" {
		return errors.New("send_to_node: node_run_id required")
	}
	// ID 由决策 + seq 定死：动作被重放时落回同一行，不会给节点连发两遍同样的话。
	act, err := s.tasks.AppendTaskActivity(ctx, TaskActivity{
		ID:     "route-send:" + decision.ID + ":" + strconv.Itoa(action.Seq),
		TaskID: task.ID, RootID: task.RootID,
		Type: ActivityTypeSystemEvent, Author: "router", Role: "system",
		Status: ActivityStatusCompleted, Body: body, NodeRunID: nodeRunID,
	})
	if err != nil {
		return err
	}
	created := act
	req, err := s.tasks.DeliverActivityToNodeRunSession(ctx, task.ID, act.ID, nodeRunID, action.BoundSessionKey)
	if err != nil {
		return fmt.Errorf("send to node: %w", err)
	}
	// 会话在跑就直接推进去；推不进去保持 queued，节点收尾按 FIFO 投。
	s.trySteerComment(ctx, task, act.ID, body, req)
	s.broadcastUpdated(&created, map[string]any{"node_run_id": req.NodeRunID, "session_key": req.SessionKey})
	return nil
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
	nodeRunID := strings.TrimSpace(action.NodeRunID)
	if nodeRunID == "" {
		return errors.New("interrupt_node: node_run_id required")
	}
	nodeID := strings.TrimSpace(action.Reason)
	if err := s.nodeInterrupter.InterruptWorkflowNodeForRouter(ctx, decision.RootID, decision.TaskID, nodeRunID, cancelReasonOf(action)); err != nil {
		return fmt.Errorf("interrupt node %s: %w", nodeRunID, err)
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
