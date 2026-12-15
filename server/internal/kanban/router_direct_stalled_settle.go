package kanban

import (
	"context"
	"log"
)

// settleAbandonedDirectStalled 是 G-ZM P1.2 的结算点：direct_stalled 回合
// Router 没选 retry_direct 时，被 stall 的直连回复行必须结算，否则永远留
// pending/running 僵尸。retry_direct 自己已结算旧行
// （applyRouteRetryDirect）；shadow 模式只记决策、真实行不动（调用方已排除）。
func (rs *RouterService) settleAbandonedDirectStalled(ctx context.Context, event RouterEvent, decision *RouterDecision) {
	if event.Kind != RouterEventDirectStalled || decisionHasRetryDirect(decision.Actions) {
		return
	}
	activityID := routerEventPayloadString(event.PayloadJSON, "activity_id")
	if activityID == "" {
		return
	}
	svc, svcErr := rs.service.ActivityServiceForRoot(rs.rootID)
	if svcErr != nil || svc == nil {
		return
	}
	if err := svc.finishPendingForDirectTurn(ctx, decision.TaskID, activityID); err != nil {
		log.Printf("[router/coordinate] direct_stalled.settle.error id=%s activity=%s err=%v", decision.ID, activityID, err)
	}
}

// decisionHasRetryDirect 报这轮决策里有没有 retry_direct 动作（其应用端自带
// 旧行结算）。G-ZM P1.2 的非重试结算据此跳过，避免双重结算。
func decisionHasRetryDirect(actions []RouterAction) bool {
	for _, action := range actions {
		if action.Kind == RouterActionRetryDirect {
			return true
		}
	}
	return false
}
