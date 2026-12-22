package kanban

// 把答复交回停住节点的动作：answer_waiting。动作分发与其它动作实现
// 在 activity_route_apply.go；从该文件拆出（硬线 500，2026-11-23）。
//
// 用户留言的直递路径（deliver_to_active_run / 中途注入 steer）已随计划 24 章删除：
// 留言进任务对话，由 Router 决定去向；这里只剩「把用户的答复交回停住的节点」。

import (
	"context"
	"errors"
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
	return errors.New("router_answer_ask requires ask_id; legacy waiting-node answers are retired")
}
