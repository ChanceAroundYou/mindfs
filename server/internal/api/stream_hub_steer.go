package api

import (
	"context"
	"crypto/rand"
	"strings"
	"time"

	"mindfs/server/internal/agent/types"
)

const batchSteerMode = "tool_batch"

func chatSteerAgent(agent string) bool {
	return agent == "codex" || agent == "claude"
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
	if len(s.Queue) == 0 || s.Queue[0].SteerMode != batchSteerMode {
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
	if q.Agent != u.Agent || q.Model != u.Model || q.Mode != u.Mode || q.Effort != u.Effort || q.FastService != u.FastService || q.PlanMode || q.Sender != nil || q.ClientCtx.Selection != nil {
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
	if q.Agent == "claude" {
		q.SteerMode = batchSteerMode
	}
}

func (h *StreamHub) claimNextAutoSteer(root, key string) (QueuedUserMessage, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.pendingSessions[key]
	if s == nil || s.RootID != root || len(s.Queue) == 0 || !s.Queue[0].autoSteer {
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
	}
	t.anchorTimestamp = time.Now().UTC().Format(time.RFC3339Nano)
	t.anchorTool, t.anchorKind, t.anchorOffset = "", "", 0
	if s.steerAnchorTurn == s.MindFSID {
		t.anchorTool, t.anchorKind, t.anchorOffset = s.steerLastTool, s.steerAnchorKind, s.steerAnchorOffset
	}
	q.SteerState = "sending"
	q.SteerToken = ""
	return *q, true
}

func (h *StreamHub) finishChatSteer(root, key string, q QueuedUserMessage, status string) {
	h.mu.Lock()
	s := h.pendingSessions[key]
	if s == nil || !s.steering() || s.Queue[0].steer != q.steer {
		h.mu.Unlock()
		return
	}
	if status == "rejected" {
		s.Queue[0].SteerState = status
		s.Queue[0].steer = nil
		h.mu.Unlock()
		return
	}
	s.Queue[0] = QueuedUserMessage{}
	s.Queue = s.Queue[1:]
	outcome := TurnWaitOutcome{Status: TurnWaitCompleted, ExchangeSeq: q.steer.seq}
	if status != "confirmed" && status != "sent" {
		q.steer = nil
		q.SteerState = status
		s.steerNotices = append(s.steerNotices, q)
		outcome = TurnWaitOutcome{Status: TurnWaitFailed, Error: "chat steer: " + status}
	} else if status == "sent" {
		outcome = TurnWaitOutcome{Status: TurnWaitSent}
	}
	if status != "rejected" && len(s.Queue) > 0 && !s.Queue[0].autoSteer {
		s.issueSteerTicketWithAhead(&s.Queue[0], 0)
	}
	h.mu.Unlock()
	h.FinishTurn(root, key, q.ID, outcome)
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
	resp := buildSessionQueueUpdatedResponse(root, key, queue, frozen)
	h.queueRevision++
	resp.Payload["queue_revision"] = h.queueRevision
	return resp
}
