package api

import (
	"context"
	"encoding/json"
	"log"
	"strings"

	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/kanban"

	"github.com/gorilla/websocket"
)

// Task 7 (Phase 2): conversation activity stream over WebSocket.
//
// The plan attaches a StreamHub directly to ActivityService. Here the hub lives
// in the per-account AppContext and kanban can only see the
// kanban.ActivityBroadcaster port (Task 5), so this file provides the adapter
// and the wire contract. Frontend filters on task_id; root_id is additive and
// mirrors the other task.* events.
const (
	EventTaskActivityCreated = "task.activity.created"
	EventTaskActivityUpdated = "task.activity.updated"
	EventTaskRouterDecision  = "task.router.decision"
)

type TaskActivityCreatedPayload struct {
	RootID   string               `json:"root_id,omitempty"`
	TaskID   string               `json:"task_id"`
	Activity *kanban.TaskActivity `json:"activity"`
}

type TaskActivityUpdatedPayload struct {
	RootID     string         `json:"root_id,omitempty"`
	TaskID     string         `json:"task_id"`
	ActivityID string         `json:"activity_id"`
	Changes    map[string]any `json:"changes"`
}

func (p TaskActivityCreatedPayload) asMap() map[string]any {
	return map[string]any{
		"root_id":  p.RootID,
		"task_id":  p.TaskID,
		"activity": p.Activity,
	}
}

func (p TaskActivityUpdatedPayload) asMap() map[string]any {
	return map[string]any{
		"root_id":     p.RootID,
		"task_id":     p.TaskID,
		"activity_id": p.ActivityID,
		"changes":     p.Changes,
	}
}

// taskActivityBroadcaster adapts kanban.ActivityBroadcaster onto the account's
// WebSocket hub. The hub is resolved lazily, so wiring at assembly time does
// not force the hub (and its connections) to exist yet.
type taskActivityBroadcaster struct {
	app *AppContext
}

// NewTaskActivityBroadcaster returns the production broadcaster for one
// account. It is stateless and safe to share.
func NewTaskActivityBroadcaster(app *AppContext) kanban.ActivityBroadcaster {
	return taskActivityBroadcaster{app: app}
}

func (b taskActivityBroadcaster) ActivityCreated(activity *kanban.TaskActivity) {
	if b.app == nil || activity == nil {
		return
	}
	b.app.GetSessionStreamHub().BroadcastAll(WSResponse{
		Type: EventTaskActivityCreated,
		Payload: TaskActivityCreatedPayload{
			RootID:   activity.RootID,
			TaskID:   activity.TaskID,
			Activity: activity,
		}.asMap(),
	})
}

func (b taskActivityBroadcaster) ActivityUpdated(activity *kanban.TaskActivity, changes map[string]any) {
	if b.app == nil || activity == nil {
		return
	}
	b.app.GetSessionStreamHub().BroadcastAll(WSResponse{
		Type: EventTaskActivityUpdated,
		Payload: TaskActivityUpdatedPayload{
			RootID:     activity.RootID,
			TaskID:     activity.TaskID,
			ActivityID: activity.ID,
			Changes:    changes,
		}.asMap(),
	})
}

func (h *WSHandler) handleSessionAnswerQuestion(ctx context.Context, conn *websocket.Conn, clientID string, req WSRequest) {
	rootID := getString(req.Payload, "root_id")
	key := getString(req.Payload, "session_key")
	agentName := getString(req.Payload, "agent")
	toolUseID := getString(req.Payload, "tool_use_id")
	if key == "" || toolUseID == "" {
		h.sendWSError(conn, clientID, req.ID, "invalid_request", "session_key and tool_use_id required")
		return
	}
	answers := parseStringMap(req.Payload["answers"])
	if len(answers) == 0 {
		h.sendWSError(conn, clientID, req.ID, "invalid_request", "answers required")
		return
	}
	uc := &usecase.Service{Registry: h.AppContext}
	if err := uc.AnswerQuestion(ctx, usecase.AnswerQuestionInput{
		RootID:     rootID,
		SessionKey: key,
		Agent:      agentName,
		ToolUseID:  toolUseID,
		Answers:    answers,
	}); err != nil {
		h.sendWSError(conn, clientID, req.ID, "session.answer_question_failed", err.Error())
		return
	}
	// 答案已经交给 agent ⇒ 这一轮是用户亲手推进的，和普通发消息一样把任务头从
	// 待处理抬到运行中。原来这个入口完全没走 OOB：会话在跑、任务却一直显示
	// 待处理（#104 现场）。收尾由 SettleSessionTurn 按会话存活判定放回。
	if svc, svcErr := h.AppContext.GetKanbanService(); svcErr == nil {
		svc.BeginOutOfBandSessionTurn(ctx, rootID, key)
	}
	// 答案已经交给 agent，任务对话里的同一张提问卡也要收口并写回答案；
	// 否则会话侧答完，任务面板会一直停在 waiting_user。
	h.AppContext.markTaskQuestionAnswered(ctx, rootID, key, toolUseID, answers)
	if manager, err := h.AppContext.GetSessionManager(rootID); err == nil {
		if sess, getErr := manager.Get(ctx, key, 0); getErr == nil && sess != nil && strings.TrimSpace(sess.TaskID) != "" {
			if svc, svcErr := h.AppContext.GetKanbanService(); svcErr == nil {
				value := false
				if _, clearErr := svc.UpdateTaskAuxFlags(ctx, rootID, sess.TaskID, kanban.TaskAuxFlagsPatch{AskUserWaiting: &value}, "aux_ask_user_answered"); clearErr != nil {
					log.Printf("[kanban] ask_user.answered.flag_clear.error root=%s task=%s session=%s err=%v", rootID, sess.TaskID, key, clearErr)
				}
			}
		}
	}
	// 卡片回答 = 提问有了答案 ⇒ 会话级的"等你回答"到此为止。上面那条只清看板任务的
	// aux 标记（且要求会话挂了任务），会话空心灯走的是另一条通道，必须在这里单独清，
	// 否则答完仍是一条空心灯挂在列表上。
	h.AppContext.GetSessionStreamHub().MarkSessionAwaiting(rootID, key, "", false)
	// 会话行的问号徽标（sessions.aux_ask_user_waiting）也必须在**提交答案这一刻**清。
	// 原来只等 tool_call_update complete 才清（updateTaskAuxFlagsFromEvent 那条），
	// 而那一手要等 agent 真的把答案当 tool result 收下才有 —— 徽标因此一直亮到
	// 那一轮结束（2026-10-20 用户实测「答完不灭，要会话结束才更新」）。
	// 这里清完 updateSessionAuxFlags 会广播 session.meta.updated ⇒ 列表立刻灭。
	h.AppContext.clearSessionAskUserWaiting(rootID, key)
	// 曾经在这里回一条 `session.answer_question.accepted`（带 req.ID 的回执）。已删除（2026-10-06）：
	// 前端零消费 —— 它提交答案后靠在本地把卡片翻成「已回答」，不需要回执；而 `sendWSMessage`
	// 也不做请求/响应配对（只对 `session.message` 这类做重发）。发一条只有空操作响应的消息
	// 属于自产自销（与已删的 `done(replay:true)` 同一类问题）。
}

func (h *WSHandler) handleSessionCancel(ctx context.Context, conn *websocket.Conn, clientID string, req WSRequest, targetTurnID uint64) {
	rootID := getString(req.Payload, "root_id")
	key := getString(req.Payload, "session_key")
	if rootID == "" || key == "" {
		h.sendWSError(conn, clientID, req.ID, "invalid_request", "root_id and session_key required")
		return
	}
	log.Printf("[ws] session.cancel root=%s session=%s request=%s target_turn=%d", rootID, key, req.ID, targetTurnID)

	streamHub := h.AppContext.GetSessionStreamHub()
	if queue, ok := streamHub.FreezeQueuedSessionMessages(key); ok {
		log.Printf("[ws] session.queue.freeze root=%s session=%s request=%s", rootID, key, req.ID)
		streamHub.BroadcastSessionQueueUpdated(rootID, key, queue)
	}

	uc := &usecase.Service{Registry: h.AppContext}
	if err := uc.CancelSessionTurn(ctx, usecase.CancelSessionTurnInput{
		RootID:       rootID,
		Key:          key,
		TargetTurnID: targetTurnID,
		TargetPinned: true,
	}); err != nil {
		if queue, changed := streamHub.UnfreezeQueuedSessionMessages(key); changed {
			streamHub.BroadcastSessionQueueUpdated(rootID, key, queue)
		}
		log.Printf("[ws] session.cancel.error root=%s session=%s request=%s err=%v", rootID, key, req.ID, err)
		h.sendWSError(conn, clientID, req.ID, "session.cancel_failed", err.Error())
		return
	}
	// 子代理「早该结束却一直显示运行」的收敛路径。
	// 残留的 pending 可能已经没有对应的活跃轮：attach 被重复认领/compact 重入覆盖后，
	// 旧 close 的终结请求被身份校验丢掉、activeTurns 也被按 key 抹掉；此时停止请求带
	// target_turn=0 落到 CancelSessionTurn 的 active==nil 分支，静默返回 —— 灯永远不灭。
	// 只要残留条目确实属于本根且是子会话，就用它自己的身份走唯一终结器清掉。
	// 顶层用户回合不走这里（SubSession=false）；真在跑的轮次也不会命中（ActiveTurnID!=0），
	// 中途若已开出新轮，身份比对会把这次迟到清理由丢掉。
	if h.reconcileOrphanedSubSessionPending(rootID, key, req.ID) {
		return
	}
	// 顶层会话的同类兜底：CLI 自发代次没有登记回合，取消请求落到 active==nil 静默
	// 丢弃，而流事件还在点亮 StreamActive 窗口 —— 用户看到「生成中」，点停止毫无效果。
	if targetTurnID == 0 && h.interruptStreamActiveSession(ctx, rootID, key, req.ID) {
		return
	}
}

// reconcileOrphanedSubSessionPending 收敛「没有活跃轮、却还挂着 pending」的子会话，
// 返回是否真的清掉了一条。
//
// 这是停止按钮对**残留** pending 的唯一入口：子会话正常收尾时 close() 会自己终结，
// 走不到这里；命中这里说明它的收尾链路已经断了（重叠 attach / compact 重入 / 身份被
// 覆盖）。清理仍走 EndSessionTurn，身份比对照旧生效 —— 期间若已开出新轮，这次迟到
// 的清理由 PendingTurnIDMatches 丢弃，不会误抹新灯。
func (h *WSHandler) reconcileOrphanedSubSessionPending(rootID, sessionKey, requestID string) bool {
	if h == nil || h.AppContext == nil {
		return false
	}
	// 先取快照再查活跃轮：顺序不能反。若先查活跃轮看到 0、之后新的 attach 登记并置了
	// 新 pending，我们就会拿「刚置上的新条目」当残留清掉。反过来时最坏只是漏清一次
	// （活跃轮又出现 → 直接放弃），用户再点一次停止即可。
	pending, found := h.AppContext.GetSessionStreamHub().PendingSessionSnapshotFound(sessionKey)
	if !found || !pending.SubSession || pending.RootID != rootID {
		return false
	}
	if usecase.ActiveTurnID(rootID, sessionKey) != 0 {
		return false
	}
	log.Printf("[ws] session.cancel.orphan_pending root=%s session=%s request=%s turn=%s", rootID, sessionKey, requestID, pending.MindFSID)
	h.AppContext.EndSessionTurn(rootID, sessionKey, requestID, pending.MindFSID)
	return true
}

// interruptStreamActiveSession 给「没有登记回合、但仍在出流」的会话补上停止语义，
// 返回是否真的把 interrupt 送进了 CLI 并处理了流活动投影。
//
// 这类代次（task-notification / 后台子代理回执 / 自动压缩后续跑）不经过 SendMessage，
// activeTurns 里没有条目；旧行为是取消静默 no-op，而流事件还在点亮 90s 的
// StreamActive 窗口 —— 用户看到「生成中」，点停止毫无效果（2026-12-12 现场：
// 三次 target_turn=0，interrupt 从未送达）。
//
// 顺序与 reconcileOrphanedSubSessionPending 一致：先取流活动证据，再复查活跃轮，
// 期间若新回合已登记就让位给正常取消路径。interrupt 成功后丢弃这条只有流事件
// 撑着的投影；若代次没真停下，后续事件会惰性重建条目，界面自纠偏。
func (h *WSHandler) interruptStreamActiveSession(ctx context.Context, rootID, sessionKey, requestID string) bool {
	if h == nil || h.AppContext == nil {
		return false
	}
	hub := h.AppContext.GetSessionStreamHub()
	if !hub.SessionStreamActive(sessionKey) {
		return false
	}
	if usecase.ActiveTurnID(rootID, sessionKey) != 0 {
		return false
	}
	interrupted, err := (&usecase.Service{Registry: h.AppContext}).InterruptSessionWithoutTurn(ctx, rootID, sessionKey)
	if err != nil {
		log.Printf("[ws] session.cancel.background_interrupt.error root=%s session=%s request=%s err=%v", rootID, sessionKey, requestID, err)
		return false
	}
	if !interrupted {
		return false
	}
	cleared := hub.ClearStreamActivePending(sessionKey)
	log.Printf("[ws] session.cancel.background_interrupt root=%s session=%s request=%s cleared=%v", rootID, sessionKey, requestID, cleared)
	return true
}

func normalizeAgentErrorMessage(err error) string {
	if err == nil {
		return "Unknown error"
	}
	raw := strings.TrimSpace(err.Error())
	if raw == "" {
		return "Unknown error"
	}
	var payload struct {
		Message string `json:"message"`
	}
	if strings.HasPrefix(raw, "{") && json.Unmarshal([]byte(raw), &payload) == nil && strings.TrimSpace(payload.Message) != "" {
		return strings.TrimSpace(payload.Message)
	}
	return raw
}

func parsePlanMessage(content string) (bool, string) {
	trimmed := strings.TrimSpace(content)
	lower := strings.ToLower(trimmed)
	if lower == "/plan" {
		return true, ""
	}
	if strings.HasPrefix(lower, "/plan ") {
		return true, strings.TrimSpace(trimmed[len("/plan"):])
	}
	return false, content
}

func getString(payload map[string]any, key string) string {
	if payload == nil {
		return ""
	}
	if value, ok := payload[key]; ok {
		if s, ok := value.(string); ok {
			return s
		}
	}
	return ""
}

func getInt(payload map[string]any, key string) int {
	if payload == nil {
		return 0
	}
	value, ok := payload[key]
	if !ok {
		return 0
	}
	switch typed := value.(type) {
	case int:
		return typed
	case float64:
		return int(typed)
	case string:
		parsed := 0
		for _, ch := range strings.TrimSpace(typed) {
			if ch < '0' || ch > '9' {
				return 0
			}
			parsed = parsed*10 + int(ch-'0')
		}
		return parsed
	default:
		return 0
	}
}

func normalizeFastServiceValue(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "on":
		return "on"
	case "off":
		return "off"
	default:
		return ""
	}
}

func getBool(payload map[string]any, key string) bool {
	if payload == nil {
		return false
	}
	value, ok := payload[key]
	if !ok {
		return false
	}
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "on", "fast":
			return true
		default:
			return false
		}
	default:
		return false
	}
}

func parseStringMap(raw any) map[string]string {
	items, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(items))
	for key, value := range items {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		switch v := value.(type) {
		case string:
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				out[key] = trimmed
			}
		case []any:
			parts := make([]string, 0, len(v))
			for _, item := range v {
				if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
					parts = append(parts, strings.TrimSpace(text))
				}
			}
			if len(parts) > 0 {
				out[key] = strings.Join(parts, ", ")
			}
		}
	}
	return out
}

func parseClientContext(payload map[string]any, rootID string) usecase.ClientContext {
	ctx := usecase.ClientContext{CurrentRoot: rootID}
	if payload == nil {
		return ctx
	}
	raw, ok := payload["context"]
	if !ok || raw == nil {
		return ctx
	}
	body, err := json.Marshal(raw)
	if err != nil {
		return ctx
	}
	if err := json.Unmarshal(body, &ctx); err != nil {
		return ctx
	}
	if ctx.CurrentRoot == "" {
		ctx.CurrentRoot = rootID
	}
	return ctx
}

// taskRouterDecisionBroadcaster adapts kanban.RouterDecisionBroadcaster onto the
// account's WS hub. Payload is deliberately a summary: the full brief/actions
// are fetched from the decision detail endpoint, not pushed to every client.
type taskRouterDecisionBroadcaster struct {
	app *AppContext
}

// NewTaskRouterDecisionBroadcaster returns the per-account Router broadcaster.
func NewTaskRouterDecisionBroadcaster(app *AppContext) kanban.RouterDecisionBroadcaster {
	return taskRouterDecisionBroadcaster{app: app}
}

func (b taskRouterDecisionBroadcaster) RouterDecisionUpdated(rootID, taskID string, decision *kanban.RouterDecision) {
	if b.app == nil || decision == nil {
		return
	}
	kinds := make([]string, 0, len(decision.Actions))
	for _, action := range decision.Actions {
		kinds = append(kinds, string(action.Kind))
	}
	b.app.GetSessionStreamHub().BroadcastAll(WSResponse{
		Type: EventTaskRouterDecision,
		Payload: map[string]any{
			"root_id": rootID,
			"task_id": taskID,
			"decision": map[string]any{
				"id":           decision.ID,
				"status":       decision.Status,
				"trigger_kind": decision.TriggerKind,
				"agreement":    decision.Agreement,
				"action_kinds": kinds,
				"latency_ms":   decision.LatencyMS,
				"error":        decision.Error,
			},
		},
	})
}
