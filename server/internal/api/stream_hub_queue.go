package api

import (
	"strings"
	"time"

	"mindfs/server/internal/api/usecase"
)

func cloneQueue(queue []QueuedUserMessage) []QueuedUserMessage {
	if len(queue) == 0 {
		return nil
	}
	out := make([]QueuedUserMessage, len(queue))
	copy(out, queue)
	return out
}

func (h *StreamHub) queueSnapshot(sessionKey string) (string, []QueuedUserMessage, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	state := h.pendingSessions[sessionKey]
	if state == nil {
		return "", nil, false
	}
	return state.RootID, state.visibleQueue(), state.QueueFrozen
}

func (h *StreamHub) EnqueueSessionMessage(rootID, sessionKey, sessionTitle string, item QueuedUserMessage) []QueuedUserMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.enqueueSessionMessageLocked(rootID, sessionKey, sessionTitle, item)
}

// HasQueuedSessionMessage 报告这个会话是否已经排着用户消息。
//
// 溢出自动重发（G-QT）用它让路：用户已经排了话，就不该把旧内容插回去。
func (h *StreamHub) HasQueuedSessionMessage(sessionKey string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	return state != nil && len(state.Queue) > 0
}

// Reserve a turn before starting its goroutine so concurrent HTTP and WS
// submissions queue behind the same active conversation.
func (h *StreamHub) reserveOrQueueSessionMessage(rootID, key, title string, item QueuedUserMessage) ([]QueuedUserMessage, bool) {
	queue, queued, _ := h.reserveOrQueueSessionMessageAuto(rootID, key, title, item, false)
	return queue, queued
}

// Claim a newly submitted eligible chat message while holding the queue lock.
// Older queue entries and ineligible messages retain their FIFO behavior.
func (h *StreamHub) reserveOrQueueSessionMessageAuto(rootID, key, title string, item QueuedUserMessage, auto bool) ([]QueuedUserMessage, bool, *QueuedUserMessage) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.ensurePendingSessionLocked(key)
	if state.steering() || state.Active || state.queueCancelInFlight || state.queuePinnedID != "" {
		// A native turn may become ready after the user has already sent text.
		// Only a fresh, unedited request in this execution can be revisited.
		if item.webChat && item.Agent == "codex" && item.steer == nil && state.Active && !state.Finishing && !state.AwaitingAnswer && !state.QueueFrozen && !state.queueCancelInFlight && state.queuePinnedID == "" && state.RootID == rootID && (state.Starting || state.User != nil && state.User.Agent == "codex") {
			item.waitExecution = state.ExecutionID
			item.autoSteer = auto
		}
		deferSteer := (state.steering() || (len(state.Queue) > 0 && state.Queue[0].waitExecution != "")) && item.steer != nil
		target := item.steer
		queue := h.enqueueSessionMessageLocked(rootID, key, title, item)
		if deferSteer {
			state.Queue[len(state.Queue)-1].steer = target
			state.Queue[len(state.Queue)-1].autoSteer = auto
			queue = cloneQueue(state.Queue)
		}
		if auto && len(queue) == 1 && queue[0].SteerToken != "" {
			q, ok := h.claimChatSteerLocked(rootID, key, queue[0].ID, queue[0].SteerToken, queue[0].SteerMode)
			if ok {
				return state.visibleQueue(), true, &q
			}
		}
		return queue, true, nil
	}
	state.RootID, state.SessionTitle, state.Active = rootID, title, true
	h.reserveExecutionLocked(state)
	state.UpdatedAt = time.Now().UTC()
	return nil, false, nil
}

func (h *StreamHub) enqueueSessionMessageLocked(rootID, sessionKey, sessionTitle string, item QueuedUserMessage) []QueuedUserMessage {
	if item.ID == "" {
		item.ID = time.Now().UTC().Format("20060102150405.000000000")
	}
	if item.Timestamp.IsZero() {
		item.Timestamp = time.Now().UTC()
	}
	state := h.ensurePendingSessionLocked(sessionKey)
	state.RootID = rootID
	if strings.TrimSpace(sessionTitle) != "" {
		state.SessionTitle = strings.TrimSpace(sessionTitle)
	}
	state.issueSteerTicket(&item)
	state.Queue = append(state.Queue, item)
	state.UpdatedAt = item.Timestamp
	return cloneQueue(state.Queue)
}

// Invalidate even if a later edit restores the same text or ID. No other
// queued message inherits the user's send-now instruction.
func (s *SessionPendingState) invalidateQueuePin(id string) {
	if s.queuePinnedID == id {
		s.queuePinnedID = ""
		s.QueueFrozen = true
		s.queueFreezeGeneration++
	}
}

func (h *StreamHub) RemoveQueuedSessionMessage(sessionKey, queueID string) []QueuedUserMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if state == nil || queueID == "" {
		return nil
	}
	for i, n := range state.steerNotices {
		if n.ID == queueID && n.SteerState != "sent" {
			state.steerNotices = append(state.steerNotices[:i], state.steerNotices[i+1:]...)
			return state.visibleQueue()
		}
	}
	next := state.Queue[:0]
	for _, item := range state.Queue {
		if item.ID == queueID && item.SteerState != "sending" {
			state.invalidateQueuePin(queueID)
			continue
		}
		next = append(next, item)
	}
	state.Queue = next
	state.UpdatedAt = time.Now().UTC()
	return cloneQueue(state.Queue)
}

func (h *StreamHub) UpdateQueuedSessionMessage(sessionKey, queueID, content string) []QueuedUserMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if state == nil || queueID == "" {
		return nil
	}
	for i := range state.Queue {
		if state.Queue[i].ID == queueID && state.Queue[i].SteerState != "sending" {
			if state.Queue[i].Content != content {
				state.invalidateQueuePin(queueID)
				state.Queue[i].waitExecution = ""
				state.Queue[i].autoSteer = false
				state.Queue[i].steer = nil
				state.Queue[i].SteerMode = ""
				state.Queue[i].SteerToken = ""
				state.Queue[i].SteerState = ""
			}
			state.Queue[i].Content = content
			break
		}
	}
	state.UpdatedAt = time.Now().UTC()
	return cloneQueue(state.Queue)
}

func (h *StreamHub) FreezeQueuedSessionMessages(sessionKey string) ([]QueuedUserMessage, bool) {
	if blank(sessionKey) {
		return nil, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if state == nil || len(state.Queue) == 0 {
		return nil, false
	}
	state.invalidateSteer()
	state.QueueFrozen = true
	state.queuePinnedID = ""
	state.queueFreezeGeneration++
	state.UpdatedAt = time.Now().UTC()
	return cloneQueue(state.Queue), true
}

func (h *StreamHub) UnfreezeQueuedSessionMessages(sessionKey string) ([]QueuedUserMessage, bool) {
	if blank(sessionKey) {
		return nil, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if state == nil || !state.QueueFrozen {
		if state == nil {
			return nil, false
		}
		return cloneQueue(state.Queue), false
	}
	state.QueueFrozen = false
	state.UpdatedAt = time.Now().UTC()
	return cloneQueue(state.Queue), true
}

func (h *StreamHub) PopQueuedSessionMessage(sessionKey, queueID string) (QueuedUserMessage, []QueuedUserMessage, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if state == nil || len(state.Queue) == 0 {
		return QueuedUserMessage{}, nil, false
	}
	if state.steering() || state.Active || state.queueCancelInFlight {
		return QueuedUserMessage{}, cloneQueue(state.Queue), false
	}
	index := 0
	if trimmedQueueID := strings.TrimSpace(queueID); trimmedQueueID != "" {
		index = -1
		for i := range state.Queue {
			if state.Queue[i].ID == trimmedQueueID {
				index = i
				break
			}
		}
		if index < 0 {
			return QueuedUserMessage{}, cloneQueue(state.Queue), false
		}
	} else if state.QueueFrozen {
		return QueuedUserMessage{}, cloneQueue(state.Queue), false
	}
	item := state.Queue[index]
	if state.queuePinnedID != "" && state.queuePinnedID != item.ID {
		return QueuedUserMessage{}, cloneQueue(state.Queue), false
	}
	state.queuePinnedID = ""
	state.Active = true
	h.reserveExecutionLocked(state)
	state.Queue = append(state.Queue[:index], state.Queue[index+1:]...)
	state.UpdatedAt = time.Now().UTC()
	return item, cloneQueue(state.Queue), true
}

func (h *StreamHub) PromoteQueuedSessionMessage(sessionKey, queueID string) ([]QueuedUserMessage, bool) {
	queue, _, _, _, ok := h.promoteQueuedForSendNow("", sessionKey, queueID, false)
	return queue, ok
}

func (h *StreamHub) promoteQueuedForSendNow(rootID, sessionKey, queueID string, pin bool) ([]QueuedUserMessage, bool, uint64, uint64, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if state == nil || len(state.Queue) == 0 || strings.TrimSpace(queueID) == "" || state.steering() || (pin && state.RootID != rootID) || state.queueCancelInFlight || state.queuePinnedID != "" {
		return nil, false, 0, 0, false
	}
	index := -1
	for i := range state.Queue {
		if state.Queue[i].ID == queueID {
			index = i
			break
		}
	}
	if index < 0 {
		return cloneQueue(state.Queue), false, 0, 0, false
	}
	state.invalidateSteer()
	if index > 0 {
		item := state.Queue[index]
		copy(state.Queue[1:index+1], state.Queue[0:index])
		state.Queue[0] = item
	}
	if pin {
		state.queuePinnedID = queueID
	}
	active := state.Active
	var target uint64
	if pin && active {
		target = usecase.ActiveTurnID(rootID, sessionKey)
		state.QueueFrozen = true
		state.queueFreezeGeneration++
		state.queueCancelInFlight = true
	} else {
		state.QueueFrozen = false
	}
	state.UpdatedAt = time.Now().UTC()
	return cloneQueue(state.Queue), active, target, state.queueFreezeGeneration, true
}

func (h *StreamHub) finishQueueSendNow(sessionKey string, generation uint64, success bool) ([]QueuedUserMessage, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if state == nil {
		return nil, false
	}
	state.queueCancelInFlight = false
	if !success || state.queueFreezeGeneration != generation || !state.QueueFrozen || state.queuePinnedID == "" || len(state.Queue) == 0 || state.Queue[0].ID != state.queuePinnedID {
		state.queuePinnedID = ""
		return cloneQueue(state.Queue), false
	}
	state.QueueFrozen = false
	return cloneQueue(state.Queue), true
}

func (h *StreamHub) BroadcastSessionQueueUpdated(rootID, sessionKey string, _ []QueuedUserMessage) {
	resp := h.queueResponse(rootID, sessionKey)
	for _, clientID := range h.GetSessionClientIDs(sessionKey, false) {
		h.SendToClient(clientID, resp)
	}
}
