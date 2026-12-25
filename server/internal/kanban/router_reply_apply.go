package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
)

// router_reply_apply.go 接线回复账本与 ApplyRouteActions：
// 记录阶段只有 recorded；应用成功后，回复类动作转 projected 并回答待答输入，
// 业务动作转 applied。未知结果在重放前先按稳定身份和确定性副作用对账；
// 需要审批的动作不记账、不跳过审批入口。

func isRouterReplyActionKind(kind RouterActionKind) bool {
	return kind == RouterActionSay || kind == RouterActionAskUser
}

func routerReplyScopeForBrief(brief *SituationBrief) (routerReplyScope, bool) {
	if brief == nil {
		return routerReplyScope{}, false
	}
	kind := RouterReplyTurnUser
	if isRuntimeEventBrief(brief) {
		kind = RouterReplyTurnEvent
	}
	var meta *RouterTurnMessageMeta
	if kind != RouterReplyTurnEvent {
		id := strings.TrimSpace(brief.Trigger.Ref)
		if um := brief.Trigger.UserMessage; um != nil && strings.TrimSpace(um.ID) != "" {
			id = strings.TrimSpace(um.ID)
		}
		if m, ok := LookupRouterTurnMessageMeta(id); ok &&
			m.RootID == brief.Task.RootID && m.TaskID == brief.Task.ID {
			meta = &m
		}
	}
	scope := routerReplyScopeFromBrief(brief, meta, kind)
	if !scope.valid() {
		return routerReplyScope{}, false
	}
	return scope, true
}

// routerReplyScopeCandidates 从持久化的决策 brief 重建本回合身份候选：
// 正常回合，以及校验失败后自动修复回合使用的独立 :repair 作用域。
func routerReplyScopeCandidates(decision *RouterDecision) []routerReplyScope {
	if decision == nil || strings.TrimSpace(decision.BriefJSON) == "" {
		return nil
	}
	var brief SituationBrief
	if err := json.Unmarshal([]byte(decision.BriefJSON), &brief); err != nil {
		return nil
	}
	base, ok := routerReplyScopeForBrief(&brief)
	if !ok {
		return nil
	}
	candidates := []routerReplyScope{base}
	if base.TurnKind != RouterReplyTurnEvent {
		repair := base
		repair.TurnKind = RouterReplyTurnRepair
		repair.TurnID += ":repair"
		repair.ReplyID += ":repair"
		candidates = append(candidates, repair)
	}
	return candidates
}

func findRouterReplyForAction(
	ctx context.Context,
	ledger *RouterReplyLedger,
	decision *RouterDecision,
	action RouterAction,
) (RouterReplyRecord, routerReplyScope, bool, error) {
	if ledger == nil {
		return RouterReplyRecord{}, routerReplyScope{}, false, nil
	}
	candidates := routerReplyScopeCandidates(decision)
	if len(candidates) == 0 {
		return RouterReplyRecord{}, routerReplyScope{}, false, nil
	}
	for _, scope := range candidates {
		replyID := RouterReplyIDForAction(scope, action)
		rec, found, err := ledger.FindReply(ctx, scope.RootID, scope.ScopeKey, replyID)
		if err != nil {
			return RouterReplyRecord{}, routerReplyScope{}, false, err
		}
		if found {
			return rec, scope, true, nil
		}
	}
	// 兼容 action_key 为空或早期记录的稳定身份查询：按回合限定后匹配动作身份。
	actionKey, keyOK := routerActionIdentityKey(action)
	replies, err := ledger.Replies(ctx, candidates[0].RootID, candidates[0].ScopeKey)
	if err != nil {
		return RouterReplyRecord{}, routerReplyScope{}, false, err
	}
	for _, rec := range replies {
		for _, scope := range candidates {
			if rec.TurnID != scope.TurnID || rec.TurnKind != scope.TurnKind {
				continue
			}
			if keyOK && rec.ActionKey != "" {
				if rec.ActionKey == actionKey {
					return rec, scope, true, nil
				}
				continue
			}
			if rec.ActionKey == "" && rec.Kind == string(action.Kind) &&
				rec.Body == routerActionSummaryBody(action) {
				return rec, scope, true, nil
			}
		}
	}
	return RouterReplyRecord{}, routerReplyScope{}, false, nil
}

func (s *ActivityService) routeReplySideEffectExists(
	ctx context.Context,
	decision *RouterDecision,
	action RouterAction,
) (bool, error) {
	switch action.Kind {
	case RouterActionMessageAgent, RouterActionRunWorkflow:
		return s.routeLaunchStructuredDispatched(ctx, decision, action)
	case RouterActionAskUser:
		effectID := routerEventEffectID(decision.ID, action.Seq)
		if effectID == "" {
			return false, nil
		}
		_, err := NewPendingAskStore(s.tasks.db).GetPendingAsk(ctx, RouterQuestionPendingAskID(effectID))
		if err == nil {
			return true, nil
		}
		if errors.Is(err, ErrPendingAskNotFound) {
			return false, nil
		}
		return false, err
	}
	return false, nil
}

func (s *ActivityService) finishRouteReplyApplied(
	ctx context.Context,
	decision *RouterDecision,
	action RouterAction,
) error {
	ledger := routerReplyLedgerForDB(s.tasks.db)
	rec, _, found, err := findRouterReplyForAction(ctx, ledger, decision, action)
	if err != nil || !found {
		return err
	}
	if isRouterReplyActionKind(action.Kind) {
		if _, err := ledger.ProjectReply(ctx, rec.RootID, rec.ScopeKey, rec.ReplyID); err != nil {
			return err
		}
		if rec.TurnKind != RouterReplyTurnEvent && strings.TrimSpace(rec.MessageID) != "" {
			if _, err := ledger.MarkPendingUserInputAnswered(ctx, rec.RootID, rec.ScopeKey, rec.MessageID, rec.ReplyID); err != nil {
				return err
			}
		}
		return nil
	}
	_, err = ledger.MarkReplyApplied(ctx, rec.RootID, rec.ScopeKey, rec.ReplyID)
	return err
}

// reconcileRouteReplyBeforeApply 决定动作是否已被账本证明执行过。
// skip=true 表示不再执行；tracked=true 表示本次执行成功后需要记账。
func (s *ActivityService) reconcileRouteReplyBeforeApply(
	ctx context.Context,
	decision *RouterDecision,
	action RouterAction,
) (skip bool, tracked bool, err error) {
	ledger := routerReplyLedgerForDB(s.tasks.db)
	rec, _, found, err := findRouterReplyForAction(ctx, ledger, decision, action)
	if err != nil || !found {
		return false, false, err
	}
	// 审批动作的副作用在获得批准后才发生；账本不能把它提前标成已应用。
	if RouterActionNeedsApproval(action) {
		return false, false, nil
	}
	if rec.State != RouterReplyStateRecorded {
		if err := s.finishRouteReplyApplied(ctx, decision, action); err != nil {
			return false, false, err
		}
		return true, false, nil
	}
	exists, err := s.routeReplySideEffectExists(ctx, decision, action)
	if err != nil {
		return false, false, err
	}
	if exists {
		if err := s.finishRouteReplyApplied(ctx, decision, action); err != nil {
			return false, false, err
		}
		return true, false, nil
	}
	return false, true, nil
}

func routerTurnHasLedgerReply(ctx context.Context, ledger *RouterReplyLedger, scope routerReplyScope) (bool, error) {
	if ledger == nil {
		return false, nil
	}
	replies, err := ledger.Replies(ctx, scope.RootID, scope.ScopeKey)
	if err != nil {
		return false, err
	}
	for _, rec := range replies {
		if rec.TurnID != scope.TurnID || rec.TurnKind != scope.TurnKind {
			continue
		}
		if rec.Kind == string(RouterActionSay) || rec.Kind == string(RouterActionAskUser) {
			return true, nil
		}
	}
	return false, nil
}

func timeoutSupplementRecord(scope routerReplyScope, action RouterAction) RouterReplyRecord {
	actionKey, _ := routerActionIdentityKey(action)
	return RouterReplyRecord{
		RootID: scope.RootID, ScopeKey: scope.ScopeKey,
		ReplyID: RouterReplyIDForAction(scope, action),
		TurnID:  scope.TurnID, TurnKind: scope.TurnKind,
		MessageID: scope.MessageID, ReplyToID: scope.ReplyToID, Source: scope.Source,
		Kind: string(action.Kind), Body: routerActionSummaryBody(action),
		ActionKey: actionKey, State: RouterReplyStateRecorded, Seq: action.Seq,
	}
}

// supplementTimeoutReplyActions 在用户回合超时时只补缺失的答复：
// 已有显式回复（本轮动作或账本记录）不补；补答记录用确定性动作身份和
// 默认正文，重投时得到同一 reply ID，不会再次追加。
func (rs *RouterService) supplementTimeoutReplyActions(
	ctx context.Context,
	decision *RouterDecision,
	brief *SituationBrief,
	actions []RouterAction,
) []RouterAction {
	if rs == nil || brief == nil || isRuntimeEventBrief(brief) {
		return actions
	}
	for _, action := range actions {
		if action.Kind == RouterActionSilent || isRouterReplyActionKind(action.Kind) {
			return actions
		}
	}
	scope, scopeOK := routerReplyScopeForBrief(brief)
	var ledger *RouterReplyLedger
	if scopeOK && rs.service != nil {
		if store, err := rs.service.taskStore(rs.rootID); err == nil && store != nil {
			ledger = routerReplyLedgerForDB(store.db)
			if existing, err := routerTurnHasLedgerReply(ctx, ledger, scope); err != nil {
				log.Printf("[router/reply] supplement.lookup.error root=%s scope=%s err=%v",
					scope.RootID, scope.ScopeKey, err)
			} else if existing {
				return actions
			}
		} else if err != nil {
			log.Printf("[router/reply] supplement.store.error root=%s err=%v", rs.rootID, err)
		}
	}
	out := SupplementTimeoutReply(actions, "")
	if len(out) == len(actions) {
		return actions
	}
	if ledger != nil && scopeOK {
		rec := timeoutSupplementRecord(scope, out[len(out)-1])
		if _, _, err := ledger.RecordReply(ctx, rec); err != nil {
			log.Printf("[router/reply] supplement.record.error root=%s scope=%s reply=%s err=%v",
				rec.RootID, rec.ScopeKey, rec.ReplyID, err)
		}
	}
	return out
}
