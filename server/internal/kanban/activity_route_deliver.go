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
// 它必须留一句事实回执，否则用户会以为又什么都没发生 —— 那正是 2026-11-19 的报障。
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
	var answered RunflowNode
	var created bool
	var err error
	sessionMode := strings.TrimSpace(action.SessionMode)
	if sessionMode == "" {
		sessionMode = RouterSessionModeContinue
	}
	answerer, ok := s.nodeAnswerer.(ActivityNodeSessionAnswerer)
	if ok {
		answered, created, err = answerer.AnswerWaitingWorkflowNodeWithSession(ctx, task.RootID, task.ID, strings.TrimSpace(action.RunflowNodeID), body, answerID, sessionMode, action.BoundSessionKey)
	} else if sessionMode == RouterSessionModeContinue && strings.TrimSpace(action.BoundSessionKey) == "" {
		answered, created, err = s.nodeAnswerer.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, strings.TrimSpace(action.RunflowNodeID), body, answerID)
	} else {
		return errors.New("answer_ask session mode is unavailable: session-aware answerer not configured")
	}
	if err != nil {
		return err
	}
	if userAct == nil {
		return nil
	}
	// 只有真的建了新尝试才说「正在重跑」；同一答复活动的重放必须诚实地说
	// 它此前已经交过（#152 的回执当年就是无条件声称重跑，而什么都没发生）。
	notice := fmt.Sprintf("已把你的答复交给「%s」节点，此前已交过，重跑正在进行，无需重复提交。", answered.NodeID)
	if created {
		notice = fmt.Sprintf("已把你的答复交给「%s」节点，正在带着答复重跑。", answered.NodeID)
	}
	act := state.take()
	if act == nil {
		act = s.newAgentActivity(task, CommentWorkflowChoiceEmpty)
		act.Body = notice
		act.Status = ActivityStatusCompleted
		if err := s.insertRouteReply(ctx, act, false); err != nil {
			return err
		}
	} else {
		if err := s.activities.UpdateBody(ctx, act.ID, notice); err != nil {
			return err
		}
		if err := s.activities.UpdateStatus(ctx, act.ID, ActivityStatusCompleted, nil); err != nil {
			return err
		}
		act.Body = notice
		act.Status = ActivityStatusCompleted
	}
	fields, err := s.markRouteReply(ctx, decision, userAct, act, action)
	if err != nil {
		return err
	}
	s.broadcastUpdated(act, map[string]any{
		"body": notice, "status": ActivityStatusCompleted,
		"purpose": fields["purpose"], "ordinal": action.Seq,
		"reply_to_id": routeUserActivityID(userAct), "router_decision_id": decision.ID,
	})
	return nil
}
