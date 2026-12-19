package kanban

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// validateRuntimeEventActions 只保留运行期事件回合的数据/状态护栏，不再是
// 动作白名单：2026-12-17 重设计裁决（spec「除禁区外，不用细粒度流程白名单、
// 动作次数限制或重复审批限制 Router 的流程选择」）移除了按回合类型的放行表与
// 默认拒绝。这里只剩：执行类动作的任务状态/在跑执行/过期 run 护栏，以及
// 监管动作要求观测块（免得 Router 用无证据的动作代替汇报）。
func validateRuntimeEventActions(brief *SituationBrief, actions []RouterAction, _ RouterConfig) error {
	for _, action := range actions {
		switch action.Kind {
		case RouterActionMessageAgent, RouterActionRunWorkflow:
			if brief == nil {
				continue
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
		case RouterActionRetryNode, RouterActionResumeRun, RouterActionEscalate,
			RouterActionCancelNode, RouterActionCancelRun, RouterActionCancelTask,
			RouterActionInterruptNode, RouterActionSendToNode:
			// 监管动作的可用性绑定在观测块上：没有观测就不该出现这个动作。
			// interrupt_node / send_to_node 也在此列：run_stalled / turn_stalled /
			// turn_interrupted 正是「一条 lane 卡住了，先停手或说句话」的现场。
			if brief == nil || brief.Supervision == nil {
				return fmt.Errorf("%s requires a supervision block", action.Kind)
			}
		}
	}
	return nil
}

// routerEventHasVerifiableOrigin keeps system-owned supervision events from
// getting a Router turn without a user message, while refusing forged or
// orphaned event rows. The event must point at its own task/Run fact; a bare
// event kind is not evidence that the task exists or that the event is real.
func routerEventHasVerifiableOrigin(ctx context.Context, svc *Service, event RouterEvent) bool {
	if svc == nil || !routerEventAllowsNoUserActivity(event.Kind) {
		return false
	}
	if event.TaskID == "" {
		return false
	}
	switch event.Kind {
	case RouterEventTurnSettled, RouterEventTurnStalled, RouterEventTaskOrphaned,
		RouterEventTurnInterrupted, RouterEventTurnHeartbeat, RouterEventScheduledCheck, RouterEventWorkerRequest:
		return true
	case RouterEventRunSettled, RouterEventRunFailed, RouterEventRunStalled,
		RouterEventStartupReconcile, RouterEventCompletionBlocked, RouterEventGateWaiting:
		if strings.TrimSpace(event.RunID) == "" {
			return false
		}
		store, err := svc.taskStore(event.RootID)
		if err != nil {
			return false
		}
		run, err := store.WorkflowRunByID(ctx, event.RunID)
		return err == nil && run != nil && run.TaskID == event.TaskID
	default:
		return false
	}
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
