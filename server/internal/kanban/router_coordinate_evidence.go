package kanban

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// validateRuntimeEventActions 是运行期白名单：只允许汇报类动作与监管写入。
// 只读工具（如 router_inspect_run）不在 actions 里，保持可用。
func validateRuntimeEventActions(brief *SituationBrief, actions []RouterAction, _ RouterConfig) error {
	for _, action := range actions {
		if brief != nil && brief.Trigger.Kind == RouterTriggerWorkerRequest {
			// worker_request 是 Worker 请 Router 裁决的越界写；节点管理动作在这里
			// 额外放行（save_workflow / patch_run 已进通用白名单，见下）。deliver
			// 不在此列：它投递的是用户留言，worker_request 回合没有来源留言（G-ZN）。
			switch action.Kind {
			case RouterActionSkipNode, RouterActionSetNodeModel, RouterActionSetNodeSession:
				continue
			}
		}
		switch action.Kind {
		case RouterActionSay, RouterActionAskUser, RouterActionSilent, RouterActionComplete,
			RouterActionRecordAcceptance, RouterActionCreateApproval,
			RouterActionSaveWorkflow, RouterActionPatchRun, RouterActionRequestWorkflowSave:
			// complete_task / record_acceptance 不属于监管动作：事件回合（例如
			// run_settled / completion_blocked）本来就是收尾时机，不该要求
			// supervision 观测块。
			// save_workflow / patch_run：用户裁定（2026-12-12）彻底放开 workflow
			// 新建/修改，运行期事件回合也能直接发，不再只限 worker_request。
			continue
		case RouterActionMessageAgent, RouterActionRunWorkflow:
			if brief == nil || !routerTurnAllowsContinuation(brief.Trigger.Kind) {
				return fmt.Errorf("%s is not allowed for runtime event turns", action.Kind)
			}
			if brief.Task.Status == StatusPaused || isTerminalStatus(brief.Task.Status) {
				return fmt.Errorf("%s is not allowed on a %s task", action.Kind, brief.Task.Status)
			}
			if brief.ActiveExecution != nil {
				return fmt.Errorf("%s is not allowed while an execution is active", action.Kind)
			}
			if brief.Trigger.Kind == RouterTriggerRunSettled &&
				(brief.LatestRun == nil || (brief.Trigger.Ref != "" && brief.LatestRun.ID != brief.Trigger.Ref)) {
				return fmt.Errorf("%s is not allowed for a stale run event", action.Kind)
			}
			continue
		case RouterActionFinishWorktree:
			// 任务结算回合本身就是收尾时机，不需要监管观测块。
			continue
		case RouterActionSettleDirectReply:
			// 结算卡住的直连回复看的是回复行本身的状态，不要求监管观测块 ——
			// 直连任务的 completion_blocked 回合就没有那个块（没有 Run）。
			continue
		case RouterActionRepointSession:
			// 运行期回合允许 router 自救 repoint；跨动作约束由 validateRouterActions 前置强制。
			continue
		case RouterActionSessionMaintenance:
			// 会话维护是用户主动要求或巡检触发的无损动作，不要求监管水位。
			continue
		case RouterActionPauseTask, RouterActionPauseRun, RouterActionResumeTask:
			// 执行层控制看 Execution 事实与 Service 状态机，不要求监管水位。
			continue
		case RouterActionNotifyUser:
			// 通知是唯一不依赖观测块的监管动作：会话回合（turn_settled）没有任何
			// 监管水位，但「这一轮停在一个失败上」正是最该告诉用户的一句话。
			// 其它事件仍要求观测块，免得 Router 用无证据的通知代替汇报。
			if brief != nil && brief.Event != nil && brief.Event.Kind == string(RouterEventTurnSettled) {
				continue
			}
			if brief == nil || brief.Supervision == nil {
				return fmt.Errorf("%s requires a supervision block", action.Kind)
			}
			continue
		case RouterActionRetryNode, RouterActionResumeRun, RouterActionEscalate,
			RouterActionCancelNode, RouterActionCancelRun, RouterActionCancelTask,
			RouterActionRetryDirect, RouterActionInterruptNode, RouterActionSendToNode:
			// 监管动作的可用性绑定在观测块上：没有观测就不该出现这个动作。
			// interrupt_node / send_to_node 也在此列：run_stalled / turn_stalled /
			// turn_interrupted 正是「一条 lane 卡住了，先停手或说句话」的现场，
			// 在这里拒掉等于让工具在唯一需要它的回合里不可用。
			if brief == nil || brief.Supervision == nil {
				return fmt.Errorf("%s requires a supervision block", action.Kind)
			}
			continue
		default:
			return fmt.Errorf("%s is not allowed for runtime event turns", action.Kind)
		}
	}
	return nil
}

// directEvidenceHolds 重查直连停摆的证据：payload 指向的回复行必须仍存在，
// 且仍停在 pending/running。会话是否又在回复不在这里判 —— 那一步留给动作校验，
// 这样「事件成立但此刻不该重试」会落成一次可解释的拒绝，而不是静默跳过。
func (rs *RouterService) directEvidenceHolds(ctx context.Context, event RouterEvent) bool {
	activityID := routerEventPayloadString(event.PayloadJSON, "activity_id")
	if activityID == "" {
		return false
	}
	store := rs.taskStore()
	if store == nil {
		return false
	}
	reply, err := NewActivityStore(store.db).Get(ctx, activityID)
	if err != nil || reply == nil {
		return false
	}
	return reply.Status == ActivityStatusPending || reply.Status == ActivityStatusRunning
}

// routerEventAttemptTurnID 给每次尝试一个独立的决策身份。同一事件重试时不能复用
// 第一次的 turn id，否则重新领取会撞上 ErrRouterDecisionExists，被当成
// 「上一轮死在应用之前」重放，模型根本不会再跑一遍。
func routerEventAttemptTurnID(event RouterEvent) string {
	turnID := strings.TrimSpace(event.TurnID)
	if turnID == "" || event.Attempt <= 0 {
		return turnID
	}
	return fmt.Sprintf("%s:a%d", turnID, event.Attempt+1)
}

// routerTurnFailureReason 把回合错误写成可读原因。超时是最需要看清的一类
// （模型慢到首字就撞死线），只写 "context deadline exceeded" 看不出撞的是
// 哪个上限；ctx 自身过期时以 ctx 为准，因为 SDK 的错误文本不一定带 DeadlineExceeded。
func routerTurnFailureReason(err error, timeout time.Duration, ctxErr error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctxErr, context.DeadlineExceeded) {
		return fmt.Sprintf("router turn timed out after %s: %v", timeout, err)
	}
	return err.Error()
}

// retryCoordinateEventTurn 把可重试的回合失败交回队列：决策落 failed 留证，
// 事件回 pending、attempt+1，下一拍重新领取。返回 true 表示已经交回，调用方
// 不能再把它推到终态。
func (rs *RouterService) retryCoordinateEventTurn(ctx context.Context, decision *RouterDecision, event RouterEvent, reason string) bool {
	if rs == nil || rs.store == nil {
		return false
	}
	if supervisionFailureKindForText(reason) != SupervisionFailureRetryable {
		return false
	}
	if event.Attempt+1 >= routerEventTurnMaxAttempts {
		return false
	}
	requeued, err := rs.store.RetryEvent(ctx, event.ID, reason)
	if err != nil {
		log.Printf("[router/coordinate] turn.retry.error event=%s err=%v", event.ID, err)
		return false
	}
	if !requeued {
		return false
	}
	if decision != nil {
		if err := rs.store.MarkDecisionStatus(ctx, decision.ID, RouterDecisionFailed, reason); err != nil {
			log.Printf("[router/coordinate] turn.retry.decision.error id=%s err=%v", decision.ID, err)
		}
		rs.broadcast(decision)
	}
	log.Printf("[router/coordinate] turn.retry event=%s task=%s attempt=%d reason=%s", event.ID, event.TaskID, event.Attempt+1, reason)
	return true
}
