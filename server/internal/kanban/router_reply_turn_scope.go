package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"strings"
	"sync"
)

// Project Router 2b：回合身份与回复账本接线。
//
// 回合身份由本次 brief 和明确的修复入口决定，随 collector 交给工具回调。
type routerReplyScope struct {
	RootID    string
	ScopeKey  string
	TurnID    string
	TurnKind  RouterReplyTurnKind
	MessageID string
	ReplyID   string
	ReplyToID string
	Source    string
}

func (s routerReplyScope) valid() bool {
	return strings.TrimSpace(s.RootID) != "" && strings.TrimSpace(s.ScopeKey) != "" &&
		strings.TrimSpace(s.TurnID) != ""
}

func configureRouterTurnScopeFromBrief(c *routerTurnCollector, brief *SituationBrief, repair bool) routerReplyScope {
	kind := RouterReplyTurnUser
	var meta *RouterTurnMessageMeta
	if isRuntimeEventBrief(brief) {
		kind = RouterReplyTurnEvent
	} else if brief != nil {
		id := brief.Trigger.Ref
		if um := brief.Trigger.UserMessage; um != nil && strings.TrimSpace(um.ID) != "" {
			id = um.ID
		}
		if m, ok := LookupRouterTurnMessageMeta(id); ok && m.RootID == brief.Task.RootID && m.TaskID == brief.Task.ID {
			meta = &m
		}
	}
	scope := routerReplyScopeFromBrief(brief, meta, kind)
	if repair {
		scope.TurnKind = RouterReplyTurnRepair
		scope.TurnID += ":repair"
		scope.ReplyID += ":repair"
	}
	c.setReplyScope(scope)
	return scope
}

func routerReplyScopeFromBrief(brief *SituationBrief, meta *RouterTurnMessageMeta, kind RouterReplyTurnKind) routerReplyScope {
	scope := routerReplyScope{TurnKind: kind}
	if brief == nil {
		return scope
	}
	scope.RootID = strings.TrimSpace(brief.Task.RootID)
	scope.ScopeKey = strings.TrimSpace(brief.Task.ID)
	messageID := strings.TrimSpace(brief.Trigger.Ref)
	if brief.Trigger.UserMessage != nil && strings.TrimSpace(brief.Trigger.UserMessage.ID) != "" {
		messageID = strings.TrimSpace(brief.Trigger.UserMessage.ID)
	}
	if brief.Event != nil && strings.TrimSpace(brief.Event.ID) != "" {
		messageID = strings.TrimSpace(brief.Event.ID)
	}
	scope.MessageID = messageID
	if meta != nil {
		if strings.TrimSpace(meta.RootID) != "" {
			scope.RootID = strings.TrimSpace(meta.RootID)
		}
		if strings.TrimSpace(meta.TaskID) != "" {
			scope.ScopeKey = strings.TrimSpace(meta.TaskID)
		}
		if strings.TrimSpace(meta.MessageID) != "" {
			scope.MessageID = strings.TrimSpace(meta.MessageID)
		}
		if strings.TrimSpace(meta.Source) != "" {
			scope.Source = strings.TrimSpace(meta.Source)
		}
		scope.ReplyID = strings.TrimSpace(meta.ReplyID)
		scope.ReplyToID = strings.TrimSpace(meta.ReplyToID)
	}
	if scope.Source == "" {
		scope.Source = string(kind)
	}
	switch kind {
	case RouterReplyTurnEvent:
		scope.TurnID = "event:" + scope.MessageID
		if scope.ReplyID == "" {
			scope.ReplyID = "event:" + scope.MessageID
		}
	default:
		if meta != nil && strings.TrimSpace(meta.TurnID) != "" {
			scope.TurnID = strings.TrimSpace(meta.TurnID)
		} else {
			scope.TurnID = "msg:" + scope.MessageID
		}
	}
	if scope.TurnKind == "" {
		scope.TurnKind = RouterReplyTurnUser
	}
	return scope
}

func ensureCollectorReplyScope(c *routerTurnCollector, brief *SituationBrief) routerReplyScope {
	if scope, ok := c.replyScopeValue(); ok {
		return scope
	}
	return configureRouterTurnScopeFromBrief(c, brief, false)
}

func routerActionSummaryBody(action RouterAction) string {
	switch action.Kind {
	case RouterActionSay:
		return action.Body
	case RouterActionAskUser:
		return action.Question
	default:
		if strings.TrimSpace(action.Summary) != "" {
			return action.Summary
		}
		if strings.TrimSpace(action.Reason) != "" {
			return action.Reason
		}
		raw, _ := json.Marshal(action)
		return string(raw)
	}
}

func (e *routerToolEnv) recordReply(action RouterAction, recorded RouterAction, err error) {
	if err != nil || e == nil || e.store == nil || e.collector == nil {
		return
	}
	scope, ok := e.collector.replyScopeValue()
	if !ok || !scope.valid() {
		return
	}
	actionKey, _ := routerActionIdentityKey(recorded)
	replyID := RouterReplyIDForAction(scope, recorded)
	rec := RouterReplyRecord{
		RootID: scope.RootID, ScopeKey: scope.ScopeKey, ReplyID: replyID,
		TurnID: scope.TurnID, TurnKind: scope.TurnKind,
		MessageID: scope.MessageID, ReplyToID: scope.ReplyToID, Source: scope.Source,
		Kind: string(recorded.Kind), Body: routerActionSummaryBody(recorded),
		ActionKey: actionKey, State: RouterReplyStateRecorded, Seq: recorded.Seq,
	}
	ctx := context.Background()
	ledger := routerReplyLedgerForDB(e.store.db)
	if _, _, err := ledger.RecordReply(ctx, rec); err != nil {
		log.Printf("[router/reply] record.error root=%s scope=%s reply=%s err=%v",
			scope.RootID, scope.ScopeKey, replyID, err)
		return
	}
	if recorded.Kind == RouterActionSay || recorded.Kind == RouterActionAskUser {
		if _, err := ledger.ProjectReply(ctx, scope.RootID, scope.ScopeKey, replyID); err != nil {
			log.Printf("[router/reply] project.error root=%s reply=%s err=%v", scope.RootID, replyID, err)
		}
		// 用户回合与接续该用户回合的修复回合都算回答用户问题；事件回合即使
		// 同文/同 scope 也不能把待答用户输入盖掉。
		if scope.TurnKind != RouterReplyTurnEvent && scope.MessageID != "" {
			if _, err := ledger.MarkPendingUserInputAnswered(ctx, scope.RootID, scope.ScopeKey, scope.MessageID, replyID); err != nil {
				log.Printf("[router/reply] answer.error root=%s message=%s err=%v", scope.RootID, scope.MessageID, err)
			}
		}
	}
}

var routerReplyLedgerByDB sync.Map

func routerReplyLedgerForDB(db *sql.DB) *RouterReplyLedger {
	if db == nil {
		return nil
	}
	if existing, ok := routerReplyLedgerByDB.Load(db); ok {
		return existing.(*RouterReplyLedger)
	}
	ledger := NewRouterReplyLedger(db)
	actual, _ := routerReplyLedgerByDB.LoadOrStore(db, ledger)
	return actual.(*RouterReplyLedger)
}

// RecordRouterPendingInputForTask 在任务消息调度前登记待答用户原文。
func RecordRouterPendingInputForTask(ctx context.Context, db *sql.DB, rootID, taskID, messageID, source, body string) {
	ledger := routerReplyLedgerForDB(db)
	if ledger == nil || strings.TrimSpace(rootID) == "" || strings.TrimSpace(taskID) == "" || strings.TrimSpace(messageID) == "" {
		return
	}
	if err := ledger.RecordPendingUserInput(ctx, rootID, taskID, messageID, source, body); err != nil {
		log.Printf("[router/reply] pending.record.error root=%s task=%s err=%v", rootID, taskID, err)
	}
}
