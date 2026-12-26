package kanban

import (
	"context"
	"fmt"
	"log"
)

// finishRouteTurn 是 route 模式的后半程：校验失败 → rejected 并回落旧路径；
// 校验通过 → 先持久化 actions（applying），再按 seq 应用，最后 applied/failed。
func (rs *RouterService) finishRouteTurn(ctx context.Context, config RouterConfig, promptHash string, brief *SituationBrief, decision *RouterDecision, result RouterAgentResult, actions []RouterAction, latency int) {
	ctx = context.Background()
	now := func(status RouterDecisionStatus, errText string) {
		decision.Status = status
		decision.Error = errText
		decision.LatencyMS = latency
		decision.PromptTokens = result.Meta.PromptTokens
		decision.CompletionTokens = result.Meta.CompletionTokens
		rs.broadcast(decision)
	}
	validationErr := validateRouterActions(brief, actions, config)
	if validationErr != nil {
		if repair, ok := rs.repairRejectedTurn(ctx, config, promptHash, brief, decision, validationErr); ok {
			latency += repair.latency
			result = mergeRepairedRouterResult(result, repair.result)
			actions = repair.actions
			if result.SessionKey != "" {
				decision.RouterSessionKey = result.SessionKey
			}
			decision.LatencyMS = latency
			validationErr = validateRouterActions(brief, actions, config)
		}
	}
	if validationErr != nil {
		errText := validationErr.Error()
		if updateErr := rs.store.UpdateDecisionResult(ctx, decision.ID, RouterDecisionRejected, actions, decision.RouterSessionKey, RouterAgreementNoRouter, errText,
			latency, result.Meta.PromptTokens, result.Meta.CompletionTokens); updateErr != nil {
			log.Printf("[router] decision.update.error id=%s err=%v", decision.ID, updateErr)
		}
		decision.Actions = actions
		rs.recordSession(ctx, config, promptHash, decision.TaskID, decision.RootID, result, RouterSessionActive, "")
		now(RouterDecisionRejected, errText)
		// 被拒回合不再回落旧路径：fallback 会按留言文本让 recommender 另挑
		// 一张已发布 workflow，用户明确的选择会被静默替换。保留模型已写下的
		// 纯文本结论，并把占位回复标成失败，让「这一轮没执行」可见。
		rs.salvageRejectedTurnText(ctx, decision, actions, errText)
		rs.failRoutePlaceholder(ctx, decision, "Router 拒绝了这一轮决策，未执行")
		return
	}
	if updateErr := rs.store.UpdateDecisionResult(ctx, decision.ID, RouterDecisionApplying, actions, decision.RouterSessionKey, RouterAgreementNoRouter, "",
		latency, result.Meta.PromptTokens, result.Meta.CompletionTokens); updateErr != nil {
		log.Printf("[router] decision.update.error id=%s err=%v", decision.ID, updateErr)
	}
	decision.Actions = actions
	rs.recordSession(ctx, config, promptHash, decision.TaskID, decision.RootID, result, RouterSessionActive, "")
	now(RouterDecisionApplying, "")

	if err := rs.applyRoute(ctx, decision); err != nil {
		log.Printf("[router] decision.apply.error id=%s task=%s err=%v", decision.ID, decision.TaskID, err)
		_ = rs.store.MarkDecisionStatus(ctx, decision.ID, RouterDecisionFailed, err.Error())
		now(RouterDecisionFailed, err.Error())
		return
	}
	if err := rs.store.MarkDecisionStatus(ctx, decision.ID, RouterDecisionApplied, ""); err != nil {
		log.Printf("[router] decision.status.error id=%s err=%v", decision.ID, err)
	}
	now(RouterDecisionApplied, "")
	// 与 fallback 对称：成功的决策也要留一行，记下动作种类——「假转交」那次
	// 线上表现是只有一条 say，但日志里什么都没有。
	log.Printf("[router] applied task=%s decision=%s actions=%d kinds=%s latency_ms=%d",
		decision.TaskID, decision.ID, len(actions), routerActionKinds(actions), latency)
}

// applyRoute 取该 root 的 ActivityService 并应用动作。ActivityService 每次新建，
// 但 runtime 状态（lane/agent/gate）都挂在长生命周期的 Service 上。
func (rs *RouterService) applyRoute(ctx context.Context, decision *RouterDecision) error {
	if decision != nil && decision.RootID != "" && decision.RootID != rs.rootID {
		return fmt.Errorf("router decision root %q differs from consumer %q", decision.RootID, rs.rootID)
	}
	svc, err := rs.service.ActivityServiceForRoot(rs.rootID)
	if err != nil {
		return fmt.Errorf("activity service: %w", err)
	}
	return svc.ApplyRouteActions(ctx, decision)
}
