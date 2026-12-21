package kanban

// 把留言交出去的两个动作：deliver 与 answer_waiting。动作分发与其它动作实现
// 在 activity_route_apply.go；从该文件拆出（硬线 500，2026-11-23）。

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// 中途注入的回执预算。steer 是「顺手提前送」，慢到这个程度时就退回节点收尾投递。
const workflowCommentSteerTimeout = 10 * time.Second

// applyRouteDeliver 把用户留言交给活动 Agent RunflowNode：显式 node_id 只投一个，
// broadcast 投给全部（每个目标一条隐藏副本），都不写只兼容恰好一个活动节点。
// 节点会话里的答复就是回执，任务对话流里的占位回复会被隐藏。
func (s *ActivityService) applyRouteDeliver(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	userAct *TaskActivity,
	state *routeApplyState,
	action RouterAction,
) error {
	// 投递体是用户留言本身；没有来源留言就没有可投递的实体。运行期回合若因
	// 守卫漏放行进到这里，也只报错，绝不用 nil userAct 杀掉进程（G-ZN）。
	if userAct == nil {
		return fmt.Errorf("%s requires an originating user activity", action.Kind)
	}
	// 校验阶段已经保证目标合法；没有活动节点时 give up，让决策落 failed 而不是
	// 把留言静默留在 pending_phase。广播/显式目标走同一入口，由 store 在一个事务
	// 里完成全体校验与写入。
	var reqs []ContinueRequest
	if action.Broadcast || strings.TrimSpace(action.NodeID) != "" {
		var nodeIDs []string
		if !action.Broadcast {
			nodeIDs = []string{strings.TrimSpace(action.NodeID)}
		}
		delivered, err := s.tasks.DeliverActivityToActiveNodes(ctx, task.ID, userAct.ID, nodeIDs, action.Broadcast)
		if err != nil {
			return err
		}
		reqs = delivered
	} else {
		req, err := s.tasks.DeliverActivityToActiveRunflowNode(ctx, task.ID, userAct.ID, "")
		if err != nil {
			return err
		}
		reqs = []ContinueRequest{req}
	}
	for _, req := range reqs {
		s.trySteerComment(ctx, task, req.CommentID, userAct.Body, req)
	}
	if err := s.hideRouteActivity(ctx, state, nil, "delivered"); err != nil {
		return err
	}
	updated, err := s.activities.Get(ctx, userAct.ID)
	if err == nil {
		s.broadcastUpdated(updated, map[string]any{"node_id": updated.RunflowNodeID, "runflow_id": updated.RunID})
	}
	return nil
}

// trySteerComment 在 agent loop 边界直接投递；失败不阻断路由。
//
//   - confirmed/sent：状态离开 open 队列，节点收尾不会再投一次。
//   - rejected：保持 queued，走既有 FIFO。
//   - unknown/传输错误：结果不可判定，永不自动重放，落一张可见的未送达卡片。
func (s *ActivityService) trySteerComment(ctx context.Context, task Task, commentID, body string, req ContinueRequest) {
	if s == nil || s.commentSteerer == nil || strings.TrimSpace(req.SessionKey) == "" {
		return
	}
	commentID = strings.TrimSpace(commentID)
	body = strings.TrimSpace(body)
	if commentID == "" || body == "" {
		return
	}
	steerCtx, cancel := context.WithTimeout(ctx, workflowCommentSteerTimeout)
	defer cancel()
	receipt, err := s.commentSteerer(steerCtx, WorkflowCommentSteerInput{
		RootID:        task.RootID,
		TaskID:        task.ID,
		RunflowNodeID: req.RunflowNodeID,
		SessionKey:    req.SessionKey,
		Body:          body,
	})
	if err != nil {
		receipt = WorkflowSteerUnknown
	}
	switch receipt {
	case WorkflowSteerConfirmed:
		_ = s.tasks.SetWorkflowCommentStatus(ctx, task.ID, commentID, CommentStatusSteerConfirmed, req.RunflowNodeID, req.SessionKey)
	case WorkflowSteerSent:
		_ = s.tasks.SetWorkflowCommentStatus(ctx, task.ID, commentID, CommentStatusSteerSent, req.RunflowNodeID, req.SessionKey)
	case WorkflowSteerRejected:
		// 适配器不支持中途注入：保留 queued，节点收尾按 FIFO 投递。
	default:
		_ = s.tasks.SetWorkflowCommentStatus(ctx, task.ID, commentID, CommentStatusUnknown, req.RunflowNodeID, req.SessionKey)
		_, _ = s.tasks.AppendTaskActivity(ctx, TaskActivity{
			ID:            "wf:comment:" + commentID + ":steer-unknown",
			TaskID:        task.ID,
			Type:          ActivityTypeAttention,
			Author:        "system",
			Role:          "system",
			Severity:      ActivitySeverityError,
			Class:         ActivityClassNeedsYou,
			Body:          "留言投递结果未知：可能已经送到，也可能没有。为避免重复，系统不会自动重发；请确认后再决定是否补发。",
			RunflowNodeID: req.RunflowNodeID,
		})
	}
}

// applyRouteAnswerWaiting 把用户答复真的交回那个停住的节点：服务重开一次带答复
// 的尝试，节点回到 running。
//
// 与 deliver 的差别就在「可见性」：deliver 把留言排进正在跑的节点会话，占位回复
// 会被隐藏（用户看不到任何动作）；这里必须留一句事实回执，否则用户会以为又什么
// 都没发生 —— 那正是 2026-11-19 的报障。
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
