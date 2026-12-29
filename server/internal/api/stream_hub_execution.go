package api

import (
	"strconv"
	"time"
)

// 执行代次属于占用，不属于用户行。续跑可以复用同一个 MindFSID。
func (h *StreamHub) reserveExecutionLocked(s *SessionPendingState) {
	h.revision++
	s.ExecutionID = strconv.FormatUint(h.revision, 36)
	s.invalidateSteer()
	s.Starting = true
	s.Finishing = false
	s.MindFSID = ""
	s.SilentCompletion = false
	s.SubSession = false
	s.TurnExcerpt = ""
	s.ToolCalls = 0
	s.runningCommands = nil
	s.Activity = SessionActivity{Kind: "waiting"}
	s.activityCallID = ""
	s.activityTimers = nil
	s.activityRunning = nil
	s.activitySubagents = nil
	s.activityAGYDispatches = nil
	s.activityUpdatedAt = time.Time{}
	s.Summary = ""
	s.UpdatedAt = time.Now().UTC()
}
func (h *StreamHub) bindExecutionLocked(s *SessionPendingState) {
	if !s.Starting {
		h.reserveExecutionLocked(s)
	}
	s.Starting = false
	h.revision++
}
func (h *StreamHub) currentExecution(key string) string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if s := h.pendingSessions[key]; s != nil {
		return s.ExecutionID
	}
	return ""
}
func (h *StreamHub) stampExecution(key string, p map[string]any) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	h.stampLocked(key, p)
}
func (h *StreamHub) stampLocked(key string, p map[string]any) {
	_, p["epoch"] = h.CompletionHead()
	p["revision"] = h.revision
	s := h.pendingSessions[key]
	if s == nil || !s.Active {
		p["background"] = true
		return
	}
	p["execution_id"] = s.ExecutionID
	p["turn_id"] = s.MindFSID
}

// 只在锁内认领一次。清理提问与写库期间仍保留占用，不能让后一轮越过。
func (h *StreamHub) claimExecution(root, key, turn, id string) (PendingSessionSnapshot, string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.pendingSessions[key]
	if s == nil || !s.Active || s.RootID != root || s.Finishing || (id != "" && s.ExecutionID != id) || (turn == "" && id == "") || (turn != "" && s.MindFSID != turn) {
		return PendingSessionSnapshot{}, "", false
	}
	s.withdrawBatchSteer()
	s.Finishing = true
	pending, _ := h.snapshotLocked(key)
	return pending, s.ExecutionID, true
}
func (h *StreamHub) commitExecution(key, request, id string, p PendingSessionSnapshot, at time.Time) (WSResponse, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.pendingSessions[key]
	if s == nil || s.ExecutionID != id || !s.Finishing {
		return WSResponse{}, false
	}
	h.clearPendingLocked(key, s)
	seq := h.RecordCompletion(p, key)
	resp := buildSessionDoneResponse(p.RootID, key, request, p.SilentCompletion)
	_, resp.Payload["epoch"] = h.CompletionHead()
	resp.Payload["completion_seq"] = seq
	resp.Payload["subSession"] = p.SubSession
	resp.Payload["revision"] = h.revision
	resp.Payload["execution_id"] = id
	resp.Payload["turn_id"] = p.MindFSID
	if !at.IsZero() {
		resp.Payload["updated_at"] = at
	}
	return resp, true
}
