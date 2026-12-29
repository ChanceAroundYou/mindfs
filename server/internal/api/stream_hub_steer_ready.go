package api

import "mindfs/server/internal/api/usecase"

// SteerPlacement is transient. It uses the same identity and offsets as the
// durable block, so delivery can settle without moving or duplicating the row.
type SteerPlacement struct {
	UserSeq   int    `json:"user_seq"`
	MindFSID  string `json:"mindfs_id"`
	Tool      string `json:"tool,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Offset    int    `json:"offset,omitempty"`
	Timestamp string `json:"timestamp,omitempty"`
}

func sameSteerSettings(q *QueuedUserMessage, request, active *PendingUserMessage) bool {
	if q.Agent != request.Agent {
		return false
	}
	if q.Agent != "codex" {
		return q.Model == request.Model && q.Mode == request.Mode && q.Effort == request.Effort && q.FastService == request.FastService
	}
	next := &q.PendingUserMessage
	if q.steerDefaults != nil {
		next = q.steerDefaults
	}
	// An omitted mode, effort or service inherits the active session. Model
	// reset is different: resolve the configured default before comparing.
	return (next.Model == active.Model || next.Model == "" && request.Model == "") &&
		(q.Mode == "" || q.Mode == active.Mode) &&
		(next.Effort == "" || next.Effort == active.Effort) &&
		(next.FastService == "" || next.FastService == active.FastService)
}

func (h *WSHandler) resumeReadyCodex(job sessionMessageJob, execution string) {
	target := h.chatSteerTarget(job)
	if target == nil {
		return
	}
	hub := h.AppContext.GetSessionStreamHub()
	q, changed := hub.bindReadyCodex(job.RootID, job.Key, execution, target)
	if !changed {
		return
	}
	hub.BroadcastSessionQueueUpdated(job.RootID, job.Key, nil)
	if q != nil {
		go h.deliverClaimedChatSteer(job.RootID, job.Key, *q)
	}
}

func (h *StreamHub) bindReadyCodex(root, key, execution string, target *chatSteerTarget) (*QueuedUserMessage, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.pendingSessions[key]
	if execution == "" || s == nil || s.RootID != root || s.ExecutionID != execution || !s.canSteer() || s.User.Agent != "codex" || target.root != root || target.turn != s.MindFSID || len(s.Queue) == 0 {
		return nil, false
	}
	// Distinct tickets own distinct anchors. Never promote an item past an
	// older manual message, a rejected send or a changed execution.
	if s.Queue[0].waitExecution != execution {
		return nil, false
	}
	for i := range s.Queue {
		q := &s.Queue[i]
		if q.waitExecution != execution {
			continue
		}
		q.waitExecution = ""
		copyTarget := *target
		q.steer = &copyTarget
		if i != 0 {
			continue
		}
		s.issueSteerTicketWithAhead(q, 0)
	}
	first := &s.Queue[0]
	if first.SteerToken == "" || first.SteerState != "" {
		return nil, false
	}
	if !first.autoSteer {
		return nil, true
	}
	first.autoSteer = false
	claimed, ok := h.claimChatSteerLocked(root, key, first.ID, first.SteerToken, first.SteerMode)
	if !ok {
		return nil, false
	}
	return &claimed, true
}

func sessionMessageAutoSteerEnabled(job sessionMessageJob) bool {
	return job.webChat && !job.DisableAutoSteer
}

func (h *WSHandler) chatQueueItem(job sessionMessageJob) QueuedUserMessage {
	item := QueuedUserMessage{webChat: job.webChat, steer: h.chatSteerTarget(job), ID: job.RequestID, PendingUserMessage: job.User, ClientCtx: job.ClientCtx}
	if job.webChat && job.User.Agent == "codex" {
		resolved := (&usecase.Service{Registry: h.AppContext}).ResolveSteerDefaults(usecase.SendMessageInput{Agent: job.User.Agent, Model: job.User.Model, Effort: job.User.Effort, FastService: job.User.FastService})
		item.steerDefaults = &PendingUserMessage{Model: resolved.Model, Effort: resolved.Effort, FastService: resolved.FastService}
	}
	return item
}
