package kanban

import (
	"context"
	"errors"
	"strings"
)

func routeSaySuppressedByHandoff(decision *RouterDecision, action RouterAction) bool {
	return action.Purpose == "progress" && decisionHasHandoff(decision)
}

// isOpeningSay 报告 action 是否本决策里的第一条 say。派发轮用它保留一句开场白：
// 用户要先看到 Router 说明「收到、准备怎么走」，再看执行动作；其余 progress 仍是
// 转交口信。按决策内容判断而不是应用状态 —— 重启重放时已经应用过的首条 say 会被
// ClaimAppliedSeq 跳过，剩下那条 progress 不能因此被误认成开场白。
func isOpeningSay(decision *RouterDecision, action RouterAction) bool {
	if decision == nil {
		return false
	}
	for _, candidate := range decision.Actions {
		if candidate.Kind == RouterActionSay {
			return candidate.Seq == action.Seq
		}
	}
	return false
}

// applyRouteSay 只更新任务状态和摘要；公开回复由任务对话接口从显式工具动作投影。
func (s *ActivityService) applyRouteSay(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	userAct *TaskActivity,
	state *routeApplyState,
	action RouterAction,
) error {
	body := strings.TrimSpace(action.Body)
	if body == "" {
		return errors.New("say body required")
	}
	if action.Synthetic {
		if decision.TriggerKind == RouterTriggerUserMessage {
			s.markTurnTaskPending(ctx, task.ID)
		}
		return nil
	}
	// 带继续动作的回合仍在执行，显式 summary 只是过程口信，不能夺取任务摘要所有权。
	if action.Purpose == "summary" && decisionHasHandoff(decision) {
		action.Purpose = "progress"
	}
	// 结算回合的最后一条 say 承担总结。显式 summary 只有在没有继续动作时才生效，
	// progress/chat 只在真正收口的 run_settled 回合回退为总结。
	if state != nil && state.settleSummarySeq == action.Seq && action.Purpose != "summary" {
		action.Purpose = "summary"
	}
	// 「实质变化」才覆盖卡片（S4）：零工具的系统结算回合把上一段总结换个说法
	// 再写一遍时，降级成 progress —— 卡片保留上一条实质结论。
	if action.Purpose == "summary" && demoteRepeatedSettlementSummary(decision, task, body) {
		action.Purpose = "progress"
	}
	// 转交口信默认不发（Plan 2026-11-22，W1-5）：同一决策里已经有执行动作时，
	// 「已交给执行会话，完成后我会汇总」这类 progress 只是把占位重复一遍。除本回合
	// 第一条 say（开场白）外全部抑制。
	if routeSaySuppressedByHandoff(decision, action) && !isOpeningSay(decision, action) {
		return nil
	}
	// purpose=summary 只对「一轮真的结算了」成立（Run 成功结算 / 会话回合结算）。
	// 模型在别的回合写了 summary 也不该让整轮失败：降级成 progress —— 正文照常
	// 留在转录与决策动作里，只是不写任务结果摘要（失败说明顶掉上一轮结论）。
	if action.Purpose == "summary" && !summaryTriggerAllowed(decision.TriggerKind) {
		action.Purpose = "progress"
	}
	// purpose=summary 是 Router 对这一轮结果写下的总结：它同时成为任务结果摘要，
	// 看板卡片/任务列表读的就是这一栏。线上 #99 的卡片上那段「changes.Now update…」
	// 是节点回复原文的直接截断，只有结算回合的总结能覆盖它。与下面「用户回合正文
	// 即摘要」的兜底不同，这条走无条件写入：任务可能已经是 success/waiting_user，
	// recordReplySummaryIfActive 在终态上不写。
	if action.Purpose == "summary" {
		return s.tasks.UpdateTaskResultSummary(ctx, task.ID, body)
	}
	// 纯回复没有 Run 可投影任务结果。只有这一轮是**用户留言**且没有执行动作的
	// chat 回答才算结果摘要：progress 是过程口信，带执行动作的 chat 是开场白，
	// 两者都没有总结所有权（W1-1）。任务头仍然要停到「待审核」，不能退回
	// 「未开始」（用户实测：#87 回复完成后卡片仍是未开始）。
	if decision.TriggerKind == RouterTriggerUserMessage {
		s.markTurnTaskPending(ctx, task.ID)
		if action.Purpose == "chat" && !decisionHasHandoff(decision) {
			return s.tasks.recordReplySummaryIfActive(ctx, task.ID, body)
		}
	}
	return nil
}
