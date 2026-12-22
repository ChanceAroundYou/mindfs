package api

import (
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"

	"mindfs/server/internal/notify"
	"mindfs/server/internal/session"
)

type StreamHub struct {
	revision        uint64
	mu              sync.RWMutex
	clients         map[string]*websocket.Conn
	connLocks       map[*websocket.Conn]*sync.Mutex
	clientNodes     map[string]string
	sessionClients  map[string]map[string]struct{}
	pendingSessions map[string]*SessionPendingState
	replayStates    map[string]*ClientReplayState
	// completions 是完成补发账本（见 stream_hub_completions.go）。它不参与 pending 状态，
	// 只是「已经跑完的会话」的短历史，用来给长时间离线的客户端补提醒。
	completions *completionRing
	// turnWaiters 是按 request_id 索引的回合等答单元（见 stream_hub_turns.go）。
	turnWaiters map[string]*turnWaitEntry
	// closedAskCalls 是按 session 记录的「已收口 ask_user call ID」集合（见
	// MarkSessionAwaiting）。它与 pending 条目解耦：条目在回合收尾时会被删除，但已收口
	// 的 call 仍要记住 —— 否则迟到/重复的 created 事件会把历史 complete 重新点亮。
	// 每会话上限 closedAskCallsPerSession，全局上限 closedAskCallSessions 防无界增长。
	closedAskCalls map[string]map[string]struct{}
}

const (
	closedAskCallsPerSession = 64
	closedAskCallSessions    = 4096
)

// turnWaitTTL 是终态结果在内存里保留的时长：快回合可能在调用方开始轮询前就已
// 结束，保留窗口让迟到的 waiter 仍能命中结果。
const turnWaitTTL = 30 * time.Minute

func NewStreamHub() *StreamHub {
	return &StreamHub{
		revision:        1,
		clients:         make(map[string]*websocket.Conn),
		connLocks:       make(map[*websocket.Conn]*sync.Mutex),
		clientNodes:     make(map[string]string),
		sessionClients:  make(map[string]map[string]struct{}),
		pendingSessions: make(map[string]*SessionPendingState),
		replayStates:    make(map[string]*ClientReplayState),
		completions:     newCompletionRing(),
		turnWaiters:     make(map[string]*turnWaitEntry),
		closedAskCalls:  make(map[string]map[string]struct{}),
	}
}

func pendingClientKey(clientID, sessionKey string) string {
	return clientID + "::" + sessionKey
}

func (h *StreamHub) clearReplayStatesForSessionLocked(sessionKey string) {
	for _, replayKey := range h.getReplayKeyListLocked(sessionKey, "") {
		delete(h.replayStates, replayKey)
	}
}

func (h *StreamHub) RegisterClient(clientID string, conn *websocket.Conn) *websocket.Conn {
	if blank(clientID) || conn == nil {
		return nil
	}
	h.mu.Lock()
	previous := h.clients[clientID]
	h.clients[clientID] = conn
	if _, ok := h.connLocks[conn]; !ok {
		h.connLocks[conn] = &sync.Mutex{}
	}
	h.mu.Unlock()
	if previous == conn {
		return nil
	}
	return previous
}

func (h *StreamHub) RegisterClientWithNode(clientID string, conn *websocket.Conn, nodeID string) *websocket.Conn {
	if blank(clientID) || conn == nil {
		return nil
	}
	nodeID = h.normalizeNodeID(nodeID)
	h.mu.Lock()
	previous := h.clients[clientID]
	h.clients[clientID] = conn
	if _, ok := h.connLocks[conn]; !ok {
		h.connLocks[conn] = &sync.Mutex{}
	}
	if nodeID != "" {
		if h.clientNodes == nil {
			h.clientNodes = make(map[string]string)
		}
		h.clientNodes[clientID] = nodeID
	}
	h.mu.Unlock()
	if previous == conn {
		return nil
	}
	return previous
}

func (h *StreamHub) normalizeNodeID(v string) string {
	return strings.TrimSpace(v)
}

func (h *StreamHub) UnregisterClient(clientID string, conn *websocket.Conn) {
	if blank(clientID) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	existing := h.clients[clientID]
	delete(h.connLocks, conn)
	if existing != conn {
		return
	}
	delete(h.clients, clientID)
	delete(h.clientNodes, clientID)
	for sessionKey, clientSet := range h.sessionClients {
		delete(clientSet, clientID)
		if len(clientSet) == 0 {
			delete(h.sessionClients, sessionKey)
		}
	}
	for _, replayKey := range h.getReplayKeyListLocked("", clientID) {
		delete(h.replayStates, replayKey)
	}
}

func (h *StreamHub) BindSessionClient(sessionKey, clientID string) {
	if blank(sessionKey) || blank(clientID) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.clients[clientID]; !ok {
		return
	}
	clientSet := h.sessionClients[sessionKey]
	if clientSet == nil {
		clientSet = make(map[string]struct{})
		h.sessionClients[sessionKey] = clientSet
	}
	clientSet[clientID] = struct{}{}
}

func (h *StreamHub) GetSessionClientIDs(sessionKey string, liveOnly bool) []string {
	if blank(sessionKey) {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	clientSet := h.sessionClients[sessionKey]
	if len(clientSet) == 0 {
		return nil
	}
	out := make([]string, 0, len(clientSet))
	for clientID := range clientSet {
		if h.clients[clientID] == nil {
			continue
		}
		if liveOnly && h.isReplayClientLocked(clientID, sessionKey) {
			continue
		}
		out = append(out, clientID)
	}
	return out
}

func (h *StreamHub) getAllClientIDs() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if len(h.clients) == 0 {
		return nil
	}
	clientIDs := make([]string, 0, len(h.clients))
	for clientID, conn := range h.clients {
		if conn != nil {
			clientIDs = append(clientIDs, clientID)
		}
	}
	return clientIDs
}

func (h *StreamHub) ListReplyingSessions() []ReplyingSessionState {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.replyingLocked()
}
func (h *StreamHub) replyingLocked() []ReplyingSessionState {
	items := make([]ReplyingSessionState, 0, len(h.pendingSessions))
	for sessionKey, state := range h.pendingSessions {
		if state == nil || blank(sessionKey) || blank(state.RootID) {
			continue
		}
		// Active 与 AwaitingAnswer 任一为真即纳入：这是「sidecar 状态」的统一出口，
		// 客户端按 AwaitingAnswer 区分空心灯、按 Active/Status 区分实心灯。
		// 之前 awaiting 被排除在外（怕点亮实心灯），代价是跨节点轮询永远看不到它。
		//
		// StreamActive 是第三条：回合边界之后仍在吐流的后台会话。它不参与 Active
		// （见 SessionPendingState.StreamActive），但必须在轮询里可见 —— 否则客户端
		// 每 5s 就会把仍在出流的会话误判成「刚完成」。静默超过 StreamOnlyActiveTTL
		// 后不再上报，给僵尸流一个上限。
		streamActive := streamOnlyActiveLocked(state)
		if !state.Active && !state.AwaitingAnswer && !streamActive {
			continue
		}
		status := ""
		if state.Active || streamActive && state.MindFSID == "" {
			status = "replying"
		}
		items = append(items, ReplyingSessionState{
			ExecutionID: state.ExecutionID, Background: !state.Active && streamActive,
			RootID:         state.RootID,
			SessionKey:     sessionKey,
			SessionTitle:   state.SessionTitle,
			Status:         status,
			Summary:        notify.PlainText(state.Summary, notify.BodyMaxRunes),
			UpdatedAt:      state.UpdatedAt,
			AwaitingAnswer: state.AwaitingAnswer,
			SubSession:     state.SubSession,
			TaskSession:    state.TaskSession,
			Silent:         state.SilentCompletion,
		})
	}
	// 排序是为了让这份列表**可比较**：ETag/304 与等待循环的签名都是「把列表内容拼成
	// 指纹」，map 的随机顺序会让同一份状态每轮算出不同指纹，于是长轮询每次都当成
	// 变化、304 永不命中。所以按 SessionKey 升序，顺序稳定不靠运气。
	sort.Slice(items, func(i, j int) bool { return items[i].SessionKey < items[j].SessionKey })
	return items
}

// ReplayPending 把一个刚挂上会话的客户端从「重放」推进到「实时」。
//
// **不从客户端取任何进度**：每次挂上都把当前回合的事件整份重发（reset 帧，见
// buildSessionStreamBatchResponse）。曾经这里接受客户端自报的 event_cursor 做增量续传，
// 那条路被删掉了 —— 它要求客户端缓存与服务端游标严格同步，而这条不变量在这套系统里
// 维持不住（游标恒为空 ⇒ 每次都是全量重发，客户端却按「增量」去 merge，于是同一段
// 正文被拼进一行新的 agent 行，表现为「ask 卡下面多出一整份正文」）。
//
// 排空循环本身保留：`GetSessionClientIDs(liveOnly=true)` 会跳过 replay 状态的客户端，
// 所以「取快照 → 排空期间新到的事件 → 切 live」之间不丢事件、不插序。
//
// 空闲会话（没有在途回合、没有待重放事件）不发 reset 帧：这类重连没有内容需要
// 重建，发了只会让客户端清一次瞬时尾巴，表现为界面闪烁。
func (h *StreamHub) ReplayPending(rootID, clientID, sessionKey string) {
	h.mu.Lock()
	h.replayStates[pendingClientKey(clientID, sessionKey)] = &ClientReplayState{
		Status: ClientStreamStatusReplay,
	}
	h.mu.Unlock()

	h.replayQueueToClient(rootID, clientID, sessionKey)
	first := true
	for {
		step := h.collectReplayStep(clientID, sessionKey)
		if first {
			// 首帧带 reset，让「ready 之后尾巴 = 服务端 buffer」无条件成立。
			// 但没有任何在途回合、也没有待重放事件时（最常见的就是空闲会话上的
			// 一次 WS 重连），这一帧只有 reset 标志、没有内容：发出去只会让客户端
			// 白白清一次瞬时尾巴再重建，表现为界面闪一下。这种空转不发。
			if !step.live || len(step.events) > 0 {
				h.SendToClient(clientID, buildSessionStreamBatchResponse(rootID, sessionKey, step.events, true))
			}
			first = false
		} else {
			h.replayStepToClient(rootID, clientID, sessionKey, step.events)
		}
		if step.live {
			return
		}
	}
}

func (h *StreamHub) HasReplayClients(rootID, sessionKey string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, replayKey := range h.getReplayKeyListLocked(sessionKey, "") {
		replay := h.replayStates[replayKey]
		if replay != nil && replay.Status == ClientStreamStatusReplay {
			return true
		}
	}
	return false
}

// ClearSessionPending 供显式移除会话使用；执行收尾走 commitExecution。
func (h *StreamHub) ClearSessionPending(sessionKey, turnID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if state == nil || (turnID != "" && turnID != state.MindFSID) {
		return
	}
	h.clearPendingLocked(sessionKey, state)
}
func (h *StreamHub) clearPendingLocked(sessionKey string, state *SessionPendingState) {
	h.revision++
	state.Finishing = false
	// 有未回答的提问 ⇒ 降级保留，不删：回合是结束了（灯不能再是实心），但 agent 在
	// 等用户，这条会话远没到"全闲"。删掉就等于把"等你回答"和"任务做完"画成同一个样子，
	// 那正是 C 要修的观感。
	if state.AwaitingAnswer {
		state.Active = false
		state.StreamActive = false
		state.User = nil
		state.ReplyingList = nil
		state.Summary = ""
		state.UpdatedAt = time.Now().UTC()
		h.clearReplayStatesForSessionLocked(sessionKey)
		return
	}
	if len(state.Queue) > 0 {
		state.Active = false
		state.StreamActive = false
		state.User = nil
		state.ReplyingList = nil
		state.Summary = ""
		state.UpdatedAt = time.Now().UTC()
	} else {
		delete(h.pendingSessions, sessionKey)
	}
	h.clearReplayStatesForSessionLocked(sessionKey)
}

func (h *StreamHub) SendToClient(clientID string, resp WSResponse) {
	if blank(clientID) {
		return
	}
	h.mu.RLock()
	conn := h.clients[clientID]
	h.mu.RUnlock()
	if conn == nil {
		return
	}
	_ = h.WriteJSON(clientID, conn, resp)
}

func (h *StreamHub) BroadcastAll(resp WSResponse) {
	for _, clientID := range h.getAllClientIDs() {
		h.SendToClient(clientID, resp)
	}
}

func (h *StreamHub) BroadcastSessionStream(rootID, sessionKey string, event *StreamEvent) {
	if event == nil {
		return
	}
	h.mu.Lock()
	stored := h.appendStreamLocked(rootID, sessionKey, *event)
	resp := buildSessionStreamResponse(rootID, sessionKey, &stored)
	h.stampLocked(sessionKey, resp.Payload)
	if s := h.pendingSessions[sessionKey]; s != nil && s.Active && stored.MindFSID != "" && s.MindFSID != stored.MindFSID {
		resp.Payload["background"] = true
		delete(resp.Payload, "execution_id")
		resp.Payload["turn_id"] = stored.MindFSID
	}
	h.mu.Unlock()
	for _, clientID := range h.GetSessionClientIDs(sessionKey, true) {
		h.SendToClient(clientID, resp)
	}
}

func (h *StreamHub) BroadcastSessionUserMessageAt(
	rootID string,
	sessionKey string,
	sessionType string,
	sessionName string,
	agentName string,
	model string,
	modelDisplayName string,
	mode string,
	effort string,
	fastService string,
	planMode bool,
	content string,
	timestamp time.Time,
	userExchangeSeq int,
	userTurnID string,
	excludeClientID string,
	queued bool,
	sender ...*session.ExchangeSender,
) string {
	return h.broadcastUserRequest("", rootID, sessionKey, sessionType, sessionName, agentName, model, modelDisplayName, mode, effort, fastService, planMode, content, timestamp, userExchangeSeq, userTurnID, excludeClientID, queued, sender...)
}

func (h *StreamHub) broadcastUserRequest(requestID string,
	rootID string,
	sessionKey string,
	sessionType string,
	sessionName string,
	agentName string,
	model string,
	modelDisplayName string,
	mode string,
	effort string,
	fastService string,
	planMode bool,
	content string,
	timestamp time.Time,
	userExchangeSeq int,
	userTurnID string,
	excludeClientID string,
	queued bool,
	sender ...*session.ExchangeSender,
) string {
	var env *session.ExchangeSender
	if len(sender) > 0 {
		env = sender[0]
	}
	pendingUser, turnID := h.setPendingUserAt(rootID, sessionKey, sessionName, agentName, model, modelDisplayName, mode, effort, fastService, planMode, content, timestamp, userExchangeSeq, userTurnID, env)
	resp := buildSessionUserMessageResponse(rootID, sessionKey, sessionType, sessionName, agentName, model, modelDisplayName, mode, effort, fastService, planMode, content, pendingUser.Timestamp, queued, userExchangeSeq, turnID, env)
	if requestID != "" {
		resp.Payload["request_id"] = requestID
		resp.Payload["exchange"].(map[string]any)["request_id"] = requestID
	}
	h.stampExecution(sessionKey, resp.Payload)
	for _, clientID := range h.GetSessionClientIDs(sessionKey, false) {
		if excludeClientID != "" && clientID == excludeClientID {
			continue
		}
		h.SendToClient(clientID, resp)
	}
	return turnID
}

func lastRunes(value string, max int) string {
	if max <= 0 || value == "" {
		return ""
	}
	if utf8.RuneCountInString(value) <= max {
		return value
	}
	runes := []rune(value)
	return "..." + string(runes[len(runes)-max:])
}

func (h *StreamHub) WriteJSON(clientID string, conn *websocket.Conn, value any) error {
	if conn == nil {
		return nil
	}
	lock := h.getConnLock(conn)
	lock.Lock()
	defer lock.Unlock()
	if err := conn.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	defer conn.SetWriteDeadline(time.Time{})
	return conn.WriteJSON(value)
}

func (h *StreamHub) getConnLock(conn *websocket.Conn) *sync.Mutex {
	h.mu.RLock()
	lock := h.connLocks[conn]
	h.mu.RUnlock()
	if lock != nil {
		return lock
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if existing := h.connLocks[conn]; existing != nil {
		return existing
	}
	created := &sync.Mutex{}
	h.connLocks[conn] = created
	return created
}

func (h *StreamHub) getReplayKeyListLocked(sessionKey, clientID string) []string {
	if len(h.replayStates) == 0 {
		return nil
	}
	keys := make([]string, 0, len(h.replayStates))
	for replayKey := range h.replayStates {
		if sessionKey != "" && !strings.HasSuffix(replayKey, "::"+sessionKey) {
			continue
		}
		if clientID != "" && !strings.HasPrefix(replayKey, clientID+"::") {
			continue
		}
		keys = append(keys, replayKey)
	}
	return keys
}
