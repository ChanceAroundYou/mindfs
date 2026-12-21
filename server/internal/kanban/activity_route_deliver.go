package kanban

// 把答复交回停住节点的动作：answer_waiting。动作分发与其它动作实现
// 在 activity_route_apply.go；从该文件拆出（硬线 500，2026-11-23）。
//
// 用户留言的直递路径（deliver_to_active_run / 中途注入 steer）已随计划 24 章删除：
// 留言进任务对话，由 Router 决定去向；这里只剩「把用户的答复交回停住的节点」。

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// applyRouteAnswerWaiting 把用户答复真的交回那个停住的节点：服务重开一次带答复
// 的尝试，节点回到 running。
//
// 回执不落 task_activities（G-WTQ 退役）：#152 的「转交之后什么都没发生」由新
// 真值承载 —— 答复进入节点会话并驱动重跑，节点投影与 Router 会话转录里的
// 这次工具调用就是用户可见的发生。
func (s *ActivityService) applyRouteAnswerWaiting(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	userAct *TaskActivity,
	state *routeApplyState,
	action RouterAction,
) error {
	// Worker 求助不伪造用户留言。按决策与目标去重，人工门仍由节点服务拒绝。
	answerID := routeUserActivityID(userAct)
	if userAct == nil {
		if decision == nil || decision.TriggerKind != RouterTriggerWorkerRequest || decision.ID == "" || strings.TrimSpace(action.RunflowNodeID) == "" {
			return fmt.Errorf("%s requires an originating user activity", action.Kind)
		}
		answerID = routerNodeAnswerPrefix + decision.ID + ":" + action.RunflowNodeID
	}
	body := strings.TrimSpace(action.Body)
	if body == "" {
		return errors.New("answer_ask body required")
	}
	if s.nodeAnswerer == nil {
		return errors.New("node answer port not configured")
	}
	var err error
	sessionMode := strings.TrimSpace(action.SessionMode)
	if sessionMode == "" {
		sessionMode = RouterSessionModeContinue
	}
	answerer, ok := s.nodeAnswerer.(ActivityNodeSessionAnswerer)
	if ok {
		// 返回值（重建的节点、是否新建尝试）只服务旧回执文案，退役后不再消费；
		// 重放不新建尝试的幂等由 answerer 按答复 ID 保证。
		_, _, err = answerer.AnswerWaitingWorkflowNodeWithSession(ctx, task.RootID, task.ID, strings.TrimSpace(action.RunflowNodeID), body, answerID, sessionMode, action.BoundSessionKey)
	} else if sessionMode == RouterSessionModeContinue && strings.TrimSpace(action.BoundSessionKey) == "" {
		_, _, err = s.nodeAnswerer.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, strings.TrimSpace(action.RunflowNodeID), body, answerID)
	} else {
		return errors.New("answer_ask session mode is unavailable: session-aware answerer not configured")
	}
	if err != nil {
		return err
	}
	return nil
}
