package api

import (
	"context"
	"crypto/rand"
	"slices"
	"strings"
	"time"

	"mindfs/server/internal/agent/types"
)

const batchSteerMode = "tool_batch"
const agySteerMode = "agy_prompt"

func chatSteerAgent(agent string) bool {
	return agent == "codex" || agent == "claude" || agent == "antigravity"
}

// Native identities stay inside the adapter closure. A ticket cannot be used
// for a different execution, even if overflow recovery reuses the user row.
type chatSteerTarget struct {
	root, turn, execution string
	ctx                   context.Context
	cancel                context.CancelFunc
	seq                   int
	anchorTool            string
	anchorTimestamp       string
	anchorKind            string
	anchorOffset          int
	send                  func(context.Context, string) (types.SteerReceipt, error)
}

func (h *StreamHub) allowChatSteer(key, turn string, user PendingUserMessage) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s := h.pendingSessions[key]; s != nil && s.Active && s.MindFSID == turn && chatSteerAgent(user.Agent) && user.Sender == nil && !user.PlanMode && !strings.HasPrefix(strings.TrimSpace(user.Content), "/") {
		s.steerUser = &user
	}
}

func (s *SessionPendingState) steering() bool {
	return len(s.Queue) > 0 && s.Queue[0].SteerState == "sending"
}

// The Claude hook can be withdrawn up to its atomic claim. Never cancel an
// already dispatched Codex RPC just because the original turn is finishing.
func (s *SessionPendingState) withdrawBatchSteer() {
	if len(s.Queue) == 0 || (s.Queue[0].SteerMode != batchSteerMode && s.Queue[0].SteerMode != agySteerMode) {
		return
	}
	q := &s.Queue[0]
	if s.steering() {
		if q.steer != nil && q.steer.cancel != nil {
			q.steer.cancel()
		}
	} else {
		q.steer = nil
		q.SteerToken = ""
		q.SteerMode = ""
	}
}

func (s *SessionPendingState) invalidateSteer() {
	s.withdrawBatchSteer()
	s.steerUser = nil
	for i := range s.Queue {
		s.Queue[i].waitExecution = ""
		if !s.steering() || i > 0 {
			s.Queue[i].autoSteer = false
			s.Queue[i].steer = nil
		}
	}
	if len(s.Queue) > 0 && !s.steering() {
		s.Queue[0].steer = nil
		s.Queue[0].SteerToken = ""
	}
}

func (s *SessionPendingState) canSteer() bool {
	return s.steerUser != nil && s.Active && s.User != nil && s.User.Agent == s.steerUser.Agent && chatSteerAgent(s.User.Agent) && s.User.Sender == nil && !s.Starting && !s.Finishing &&
		s.BaseExchangeSeq > 0 && s.MindFSID != "" && s.ExecutionID != "" && !s.AwaitingAnswer && !s.SubSession && !s.TaskSession && !s.SilentCompletion &&
		!s.QueueFrozen && !s.queueCancelInFlight && s.queuePinnedID == ""
}

func (s *SessionPendingState) issueSteerTicket(q *QueuedUserMessage) {
	s.issueSteerTicketWithAhead(q, len(s.Queue))
}

func (s *SessionPendingState) issueSteerTicketWithAhead(q *QueuedUserMessage, ahead int) {
	q.SteerMode = ""
	target := q.steer
	q.steer = nil
	q.SteerToken = ""
	if target == nil || target.root != s.RootID || ahead > 0 || !s.canSteer() || target.turn != s.MindFSID {
		return
	}
	u := s.steerUser
	if !sameSteerSettings(q, u, s.User) || q.PlanMode || q.Sender != nil || q.ClientCtx.Selection != nil {
		return
	}
	text := strings.TrimSpace(q.Content)
	if text == "" || strings.HasPrefix(text, "/") || strings.Contains(text, "[file:") || strings.Contains(text, ".mindfs/upload/") {
		return
	}
	target.execution = s.ExecutionID
	target.seq = s.BaseExchangeSeq
	q.steer = target
	q.SteerToken = rand.Text()
	switch q.Agent {
	case "claude":
		q.SteerMode = batchSteerMode
	case "antigravity":
		q.SteerMode = agySteerMode
	}
}

func (h *StreamHub) claimNextAutoSteer(root, key string) (QueuedUserMessage, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.pendingSessions[key]
	if s == nil || s.RootID != root || s.steering() || len(s.Queue) == 0 || !s.Queue[0].autoSteer {
		return QueuedUserMessage{}, false
	}
	q := &s.Queue[0]
	q.autoSteer = false
	s.issueSteerTicketWithAhead(q, 0)
	return h.claimChatSteerLocked(root, key, q.ID, q.SteerToken, q.SteerMode)
}

func (h *StreamHub) claimChatSteer(root, key, id, token, mode string) (QueuedUserMessage, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.claimChatSteerLocked(root, key, id, token, mode)
}

func (h *StreamHub) claimChatSteerLocked(root, key, id, token, mode string) (QueuedUserMessage, bool) {
	s := h.pendingSessions[key]
	if s == nil || root == "" || s.RootID != root || token == "" || !s.canSteer() || len(s.Queue) == 0 {
		return QueuedUserMessage{}, false
	}
	q := &s.Queue[0]
	t := q.steer
	if mode != q.SteerMode || q.ID != id || q.SteerToken != token || t == nil || t.root != root || t.execution != s.ExecutionID || t.turn != s.MindFSID || t.seq != s.BaseExchangeSeq {
		return QueuedUserMessage{}, false
	}
	if mode == batchSteerMode {
		t.ctx, t.cancel = context.WithTimeout(context.Background(), 2*time.Minute)
	} else if mode == agySteerMode {
		t.ctx, t.cancel = context.WithTimeout(context.Background(), 10*time.Second)
	}
	t.anchorTimestamp = time.Now().UTC().Format(time.RFC3339Nano)
	t.anchorTool, t.anchorKind, t.anchorOffset = "", "", 0
	if s.steerAnchorTurn == s.MindFSID {
		t.anchorTool, t.anchorKind, t.anchorOffset = s.steerLastTool, s.steerAnchorKind, s.steerAnchorOffset
	}
	s.steerSerial++
	q.steerOrder = s.steerSerial
	q.Placement = &SteerPlacement{UserSeq: t.seq, MindFSID: t.turn, Tool: t.anchorTool, Kind: t.anchorKind, Offset: t.anchorOffset, Timestamp: t.anchorTimestamp}
	q.SteerState = "sending"
	q.SteerToken = ""
	return *q, true
}

// AGY responds to a prompt only when the next prompt takes over or the
// conversation goes idle. Keep the submitted text read-only outside the FIFO.
func (h *StreamHub) markAGYSubmitted(root, key string, q QueuedUserMessage) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.pendingSessions[key]
	if s == nil || s.RootID != root || q.SteerMode != agySteerMode || !s.steering() || s.Queue[0].steer != q.steer {
		return false
	}
	q.SteerState = "sent"
	s.steerNotices = append(s.steerNotices, q)
	s.advanceSteerQueue()
	return true
}

func (s *SessionPendingState) advanceSteerQueue() {
	s.Queue[0] = QueuedUserMessage{}
	s.Queue = s.Queue[1:]
	if len(s.Queue) > 0 && !s.Queue[0].autoSteer {
		s.issueSteerTicketWithAhead(&s.Queue[0], 0)
	}
}

func (s *SessionPendingState) restoreRejectedSteer(q QueuedUserMessage) {
	q.steer = nil
	q.autoSteer = false
	q.SteerState = "rejected"
	q.Placement = nil
	// Replies can come back in either order. A still-writing head stays
	// pinned until its own result arrives, then joins the same ordering.
	at := 0
	if s.steering() {
		at++
	}
	for at < len(s.Queue) && s.Queue[at].steerOrder > 0 && s.Queue[at].steerOrder < q.steerOrder {
		at++
	}
	s.Queue = slices.Insert(s.Queue, at, q)
}

func (h *StreamHub) finishChatSteer(root, key string, q QueuedUserMessage, status string) string {
	h.mu.Lock()
	s := h.pendingSessions[key]
	if s == nil || s.RootID != root || q.steer == nil {
		h.mu.Unlock()
		return "unknown"
	}
	if s.steering() && s.Queue[0].steer == q.steer {
		if status == "rejected" {
			s.Queue = slices.Delete(s.Queue, 0, 1)
			s.restoreRejectedSteer(q)
			h.mu.Unlock()
			return status
		}
		s.advanceSteerQueue()
	} else {
		idx := slices.IndexFunc(s.steerNotices, func(item QueuedUserMessage) bool {
			return item.steer == q.steer && item.ID == q.ID && item.SteerState == "sent"
		})
		if idx < 0 {
			h.mu.Unlock()
			return "unknown"
		}
		s.steerNotices = slices.Delete(s.steerNotices, idx, idx+1)
		if status == "rejected" {
			if s.ExecutionID == q.steer.execution && s.MindFSID == q.steer.turn {
				s.restoreRejectedSteer(q)
				h.mu.Unlock()
				return status
			}
			status = "unknown"
		}
	}
	outcome := TurnWaitOutcome{Status: TurnWaitCompleted, ExchangeSeq: q.steer.seq}
	if status != "confirmed" && status != "sent" && status != "agy_sent" {
		q.steer = nil
		q.SteerState = status
		s.steerNotices = append(s.steerNotices, q)
		outcome = TurnWaitOutcome{Status: TurnWaitFailed, Error: "chat steer: " + status}
	} else if status == "sent" || status == "agy_sent" {
		outcome = TurnWaitOutcome{Status: TurnWaitSent}
	}
	h.mu.Unlock()
	h.FinishTurn(root, key, q.ID, outcome)
	return status
}

func (s *SessionPendingState) visibleQueue() []QueuedUserMessage {
	queue := cloneQueue(s.Queue)
	if len(queue) > 0 && !s.canSteer() {
		queue[0].SteerToken = ""
	}
	return append(queue, s.steerNotices...)
}

// Take the queue, freeze flag and revision together, including on reconnect.
func (h *StreamHub) queueResponse(root, key string) WSResponse {
	h.steerJournalMu.Lock()
	defer h.steerJournalMu.Unlock()
	records := h.readSteerNotices(root, key)
	h.mu.Lock()
	defer h.mu.Unlock()
	var queue []QueuedUserMessage
	frozen := false
	if s := h.pendingSessions[key]; s != nil {
		if root == "" {
			root = s.RootID
		}
		if root == s.RootID {
			queue = s.visibleQueue()
			frozen = s.QueueFrozen
		}
	}
	queue = mergeSteerNotices(queue, records)
	resp := buildSessionQueueUpdatedResponse(root, key, queue, frozen)
	h.queueRevision++
	resp.Payload["queue_revision"] = h.queueRevision
	return resp
}
