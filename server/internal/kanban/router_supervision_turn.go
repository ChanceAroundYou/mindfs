package kanban

import (
	"context"
	"log"
	"strings"
	"time"
)

// stopSupervisionForUser 是「监管写动作预算用尽」的内部收场动作（名字沿用历史锚点；
// T2 起语义已改为「内部暂停」）。它只做两件事：
//   - 决策标 rejected 并带上原因（账本里能查到为什么没执行写动作）；
//   - 把「预算暂停」这一事实落库（同任务幂等去重），供跨重启恢复与重复耗尽去重。
//
// 它**不再**把任务投影成 waiting_user、不再写 attention/ask、不再请求用户批准：
// 预算用尽是资源保护，不是业务决定，也不是模型犯错。任务保持既有管理状态，继续由
// 低频只读核查观察；预算窗口恢复后回到既有授权与幂等路径重新评估，不扩权。
// 写动作上限、direct retry cap、quota hold 等保护都在校验侧独立生效，与此处无关。
//
// 事件标 done 而不是 failed：预算用尽是一次正常的内部暂停，不是执行失败；failed
// 会让启动对账/重扫把它当成「这一轮没处理完」再拉起来。
func (rs *RouterService) stopSupervisionForUser(ctx context.Context, decision *RouterDecision, eventID, reason string) {
	if rs == nil || rs.store == nil || decision == nil {
		return
	}
	if err := rs.store.MarkDecisionStatus(ctx, decision.ID, RouterDecisionRejected, reason); err != nil {
		log.Printf("[router/coordinate] decision.fail.error id=%s err=%v", decision.ID, err)
	}
	decision.Status = RouterDecisionRejected
	decision.Error = reason
	rs.broadcast(decision)

	reason = strings.TrimSpace(reason)
	pause := supervisionBudgetPause{
		RootID:   decision.RootID,
		TaskID:   decision.TaskID,
		PauseKey: supervisionBudgetPauseKey(decision.TaskID),
		Kind:     string(decision.TriggerKind),
		Reason:   reason,
	}
	if err := rs.store.recordSupervisionBudgetPause(ctx, pause, time.Now().UTC()); err != nil {
		log.Printf("[router/coordinate] supervision.budget_pause.error task=%s err=%v", decision.TaskID, err)
	}
	rs.completeCoordinatedEvent(ctx, eventID, RouterEventDone, "supervision_budget_exhausted: "+reason)
}
