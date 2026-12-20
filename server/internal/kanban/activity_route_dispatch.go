package kanban

import "strings"

// 动作分发表。从 activity_route_apply.go 拆出来（硬线 500）：那个文件同时装着
// 「这一轮能不能执行」的前置闸门与逐动作派发，加动作时会顶破 500 行。
//
// applyRouteActionKind 只负责派发；前置闸门（角色授权、没有来源留言时能不能动）
// 留在调用方，因为那两条要先于任何副作用成立。

import (
	"context"
	"fmt"
)

func (s *ActivityService) applyRouteActionKind(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	userAct *TaskActivity,
	state *routeApplyState,
	action RouterAction,
) error {
	switch action.Kind {
	case RouterActionSay:
		return s.applyRouteSay(ctx, decision, task, userAct, state, action)
	case RouterActionRenameTask:
		return s.applyRouteRenameTask(ctx, task, action)
	case RouterActionAskUser:
		return s.applyRouteAskUser(ctx, decision, task, userAct, state, action)
	case RouterActionMessageAgent:
		return s.applyRouteMessageAgent(ctx, decision, task, userAct, state, action)
	case RouterActionRunWorkflow:
		return s.applyRouteRunWorkflow(ctx, decision, task, userAct, state, action)
	case RouterActionComplete:
		return s.applyRouteComplete(ctx, decision, task, action)
	case RouterActionRecordAcceptance:
		return s.applyRouteRecordAcceptance(ctx, decision, task, action)
	case RouterActionDeliver:
		return s.applyRouteDeliver(ctx, decision, task, userAct, state, action)
	case RouterActionAnswerWaiting:
		if strings.TrimSpace(action.AskID) != "" {
			return s.applyRouteAnswerAsk(ctx, decision, task, userAct, state, action)
		}
		return s.applyRouteAnswerWaiting(ctx, decision, task, userAct, state, action)
	case RouterActionSilent:
		return s.hideRouteActivity(ctx, state, nil, "silent")
	case RouterActionRetryNode:
		return s.applyRouteRetryNode(ctx, decision, action)
	case RouterActionFinishWorktree:
		return s.applyRouteFinishWorktree(ctx, decision, task, action)
	case RouterActionSessionMaintenance:
		return s.applyRouteSessionMaintenance(ctx, decision, task, action)
	case RouterActionRepointSession:
		return s.applyRouteRepointSession(ctx, task, action)
	case RouterActionNotifyUser:
		return s.applyRouteNotifyUser(ctx, decision, task, action)
	case RouterActionResumeRun:
		return s.applyRouteResumeRun(ctx, decision, action)
	case RouterActionEscalate:
		return s.applyRouteEscalate(ctx, decision, task, action)
	case RouterActionCancelNode:
		return s.applyRouteCancelNode(ctx, decision, task, action)
	case RouterActionInterruptNode:
		return s.applyRouteInterruptNode(ctx, decision, task, action)
	case RouterActionSendToNode:
		return s.applyRouteSendToNode(ctx, decision, task, action)
	case RouterActionRestoreNode:
		return s.applyRouteRestoreNode(ctx, decision, task, action)
	case RouterActionSetNodeStatus:
		return s.applyRouteSetNodeStatus(ctx, decision, task, action)
	case RouterActionWithdrawComment:
		return s.applyRouteWithdrawComment(ctx, decision, task, action)
	case RouterActionReconcileNodeState:
		return s.applyRouteReconcileNodeState(ctx, decision, task, action)
	case RouterActionCancelRun:
		return s.applyRouteCancelRun(ctx, decision, task, action)
	case RouterActionPauseTask:
		return s.applyRoutePauseTask(ctx, decision, task, action)
	case RouterActionPauseRun:
		return s.applyRoutePauseRun(ctx, decision, task, action)
	case RouterActionResumeTask:
		return s.applyRouteResumeTask(ctx, decision, action)
	case RouterActionCancelTask:
		return s.applyRouteCancelTask(ctx, decision, task, action)
	case RouterActionSetNodeModel:
		return s.applyRouteSetNodeModel(ctx, decision, task, action)
	case RouterActionSetNodeSession:
		return s.applyRouteSetNodeSession(ctx, decision, task, action)
	case RouterActionSkipNode:
		return s.applyRouteSkipNode(ctx, decision, task, action)
	case RouterActionPatchRun:
		return s.applyRoutePatchRun(ctx, decision, task, action)
	case RouterActionSaveWorkflow:
		return s.applyRouteSaveWorkflow(ctx, decision, task, action)
	case RouterActionRequestWorkflowSave:
		return s.applyRouteRequestWorkflowSave(ctx, decision, task, action)
	case RouterActionCreateApproval:
		return s.applyRouteCreateApproval(ctx, decision, task, action)
	default:
		return fmt.Errorf("unsupported action %q", action.Kind)
	}
}
