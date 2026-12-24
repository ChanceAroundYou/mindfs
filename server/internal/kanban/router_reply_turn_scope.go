package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Project Router 2b：回合身份与回复账本接线。
//
// 用户、事件、修复回合分别进入不同 turn_kind；修复回合由同一个 goroutine 上
// 新 collector 没有经过 routerTurnMessageAt 识别。这里保存最小 goroutine 局部
// 状态：pending collector 等待 routerTurnMessageAt 绑定用户/事件身份；若新
// collector 直接开始工具调用，则继承上一轮并标记为 repair。并发回合各自在
// 自己的 goroutine，互不串线。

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

type routerTurnGoroutineState struct {
	pending   *routerTurnCollector
	active    routerReplyScope
	activeSet bool
	updated   time.Time
}

var routerTurnScopeRegistry = struct {
	sync.Mutex
	byGoroutine map[uint64]*routerTurnGoroutineState
}{byGoroutine: make(map[uint64]*routerTurnGoroutineState)}

func routerCurrentGoroutineID() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	line := string(buf[:n])
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return 0
	}
	id, _ := strconv.ParseUint(fields[1], 10, 64)
	return id
}

func routerGoroutineStateLocked(id uint64) *routerTurnGoroutineState {
	state := routerTurnScopeRegistry.byGoroutine[id]
	if state == nil {
		state = &routerTurnGoroutineState{}
		routerTurnScopeRegistry.byGoroutine[id] = state
	}
	state.updated = time.Now()
	// 回合结束后 goroutine 退出，状态不会再有消费者；超过一小时的旧条目在
	// 表变大时回收，避免长进程按历史回合数持续堆积。
	if len(routerTurnScopeRegistry.byGoroutine) > 1024 {
		cutoff := time.Now().Add(-time.Hour)
		for gid, st := range routerTurnScopeRegistry.byGoroutine {
			if gid != id && st.updated.Before(cutoff) {
				delete(routerTurnScopeRegistry.byGoroutine, gid)
			}
		}
	}
	return state
}

func registerPendingRouterCollector(c *routerTurnCollector) {
	if c == nil {
		return
	}
	id := routerCurrentGoroutineID()
	if id == 0 {
		return
	}
	routerTurnScopeRegistry.Lock()
	state := routerGoroutineStateLocked(id)
	state.pending = c
	routerTurnScopeRegistry.Unlock()
}

// configureRouterTurnScopeFromBrief 在 routerTurnMessageAt 中调用：把本轮
// 身份绑定到同 goroutine 刚创建的 collector，供事件静默/回复账本使用。
func configureRouterTurnScopeFromBrief(brief *SituationBrief, meta *RouterTurnMessageMeta, kind RouterReplyTurnKind) routerReplyScope {
	scope := routerReplyScopeFromBrief(brief, meta, kind)
	if !scope.valid() && !scope.TurnKind.valid() {
		return scope
	}
	id := routerCurrentGoroutineID()
	routerTurnScopeRegistry.Lock()
	state := routerGoroutineStateLocked(id)
	pending := state.pending
	state.pending = nil
	state.active = scope
	state.activeSet = true
	routerTurnScopeRegistry.Unlock()
	if pending != nil && scope.valid() {
		pending.setReplyScope(scope)
	}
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

func (k RouterReplyTurnKind) valid() bool {
	return k == RouterReplyTurnUser || k == RouterReplyTurnEvent || k == RouterReplyTurnRepair
}

// ensureCollectorReplyScope 在工具记录前兜底绑定身份：
//   - 正常用户/事件回合：routerTurnMessageAt 已绑定，直接返回；
//   - 修复回合：新 collector 没经过 routerTurnMessageAt，继承上一轮并标 repair；
//   - 直接调用工具的测试/兼容路径：从 brief 推导，默认 user/event。
func ensureCollectorReplyScope(c *routerTurnCollector, brief *SituationBrief) routerReplyScope {
	if c == nil {
		return routerReplyScope{}
	}
	if scope, ok := c.replyScopeValue(); ok {
		return scope
	}
	id := routerCurrentGoroutineID()
	routerTurnScopeRegistry.Lock()
	state := routerGoroutineStateLocked(id)
	pending := state.pending
	active := state.active
	activeSet := state.activeSet
	if pending == c {
		state.pending = nil
	}
	routerTurnScopeRegistry.Unlock()
	var scope routerReplyScope
	switch {
	case pending == c && activeSet && active.valid():
		scope = active
		scope.TurnKind = RouterReplyTurnRepair
		scope.TurnID = active.TurnID + ":repair"
		scope.ReplyID = active.ReplyID + ":repair"
	default:
		kind := RouterReplyTurnUser
		if brief != nil && (brief.Event != nil || isRuntimeEventBrief(brief)) {
			kind = RouterReplyTurnEvent
		}
		scope = routerReplyScopeFromBrief(brief, nil, kind)
	}
	if scope.valid() {
		c.setReplyScope(scope)
		routerTurnScopeRegistry.Lock()
		state.active = scope
		state.activeSet = true
		routerTurnScopeRegistry.Unlock()
	}
	return scope
}

func currentRouterTurnKind() RouterReplyTurnKind {
	id := routerCurrentGoroutineID()
	routerTurnScopeRegistry.Lock()
	state := routerTurnScopeRegistry.byGoroutine[id]
	if state == nil || !state.activeSet {
		routerTurnScopeRegistry.Unlock()
		return RouterReplyTurnUser
	}
	kind := state.active.TurnKind
	routerTurnScopeRegistry.Unlock()
	if !kind.valid() {
		return RouterReplyTurnUser
	}
	return kind
}

func ResetRouterTurnScopeForTest() {
	routerTurnScopeRegistry.Lock()
	routerTurnScopeRegistry.byGoroutine = make(map[uint64]*routerTurnGoroutineState)
	routerTurnScopeRegistry.Unlock()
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
