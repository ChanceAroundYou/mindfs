package api

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

// SessionActivity is a projection of the current execution, independent of replay retention.
type SessionActivity struct {
	Kind     string `json:"kind"`
	WakeAtMS int64  `json:"wake_at_ms,omitempty"`
}

const maxScheduledWait = 24 * time.Hour
const scheduledWaitGrace = time.Minute

func wakeAtMillis(v any) int64 {
	var n int64
	switch x := v.(type) {
	case int:
		n = int64(x)
	case int64:
		n = x
	case json.Number:
		n, _ = strconv.ParseInt(string(x), 10, 64)
	case float64:
		if x > 0 && x < float64(math.MaxInt64) && math.Trunc(x) == x {
			n = int64(x)
		}
	}
	if n <= 0 {
		return 0
	}
	return n
}

// Timers remain live across text and other tools until their own terminal update.
func (s *SessionPendingState) currentActivity() SessionActivity {
	activity := s.Activity
	if activity.Kind == "waiting" && len(s.activityRunning) > 0 {
		activity.Kind = "tool"
	}
	for _, wake := range s.activityTimers {
		if s.activityUpdatedAt.After(time.UnixMilli(wake)) {
			continue
		}
		if activity.Kind != "scheduled_wait" || wake < activity.WakeAtMS {
			activity = SessionActivity{Kind: "scheduled_wait", WakeAtMS: wake}
		}
	}
	return activity
}

func (s *SessionPendingState) observeActivity(event StreamEvent) {
	if !s.Active || s.Finishing || (event.MindFSID != "" && s.MindFSID != event.MindFSID) {
		return
	}
	switch event.Type {
	case "thought_chunk":
		if chunk, ok := event.Data.(agenttypes.ThoughtChunk); ok && (chunk.ParentToolUseID != "" || chunk.TaskID != "") {
			return
		}
		s.activityUpdatedAt = time.Now()
		s.Activity = SessionActivity{Kind: "thinking"}
	case "message_chunk", "message_correction":
		if chunk, ok := event.Data.(agenttypes.MessageChunk); ok && (chunk.ParentToolUseID != "" || chunk.TaskID != "") {
			return
		}
		s.activityUpdatedAt = time.Now()
		s.Activity = SessionActivity{Kind: "generating"}
	case "message_done":
		if done, ok := event.Data.(agenttypes.MessageDone); ok && (done.ParentToolUseID != "" || done.TaskID != "") {
			return
		}
		s.activityUpdatedAt = time.Now()
		s.Activity = SessionActivity{Kind: "waiting"}
	case "tool_call", "tool_call_update":
		call, ok := event.Data.(agenttypes.ToolCall)
		if !ok {
			return
		}
		if parent, _ := call.Meta["parentToolUseId"].(string); parent != "" {
			return
		}
		if task, _ := call.Meta["taskId"].(string); task != "" {
			return
		}
		id := strings.TrimSpace(call.CallID)
		if id == "" {
			return
		}
		status := strings.ToLower(strings.TrimSpace(call.Status))
		if status == "" {
			if !s.activityRunning[id] {
				return
			}
		} else if status == "running" || status == "in_progress" {
			if s.activityRunning == nil {
				s.activityRunning = make(map[string]bool)
			}
			s.activityRunning[id] = true
			s.activityCallID = id
			s.activityUpdatedAt = time.Now()
			s.Activity = SessionActivity{Kind: "tool"}
		} else if status == "complete" || status == "completed" || status == "failed" || status == "cancelled" || status == "canceled" {
			delete(s.activityRunning, id)
			delete(s.activityTimers, id)
			s.activityUpdatedAt = time.Now()
			if s.activityCallID == id {
				s.activityCallID = ""
				s.Activity = SessionActivity{Kind: "waiting"}
			}
			return
		} else {
			return
		}
		if value, present := call.Meta["wake_at_ms"]; present {
			wake := wakeAtMillis(value)
			deadline := time.UnixMilli(wake)
			now := time.Now()
			if wake > 0 && deadline.After(now) && deadline.Sub(now) <= maxScheduledWait {
				if s.activityTimers == nil {
					s.activityTimers = make(map[string]int64)
				}
				if previous := s.activityTimers[id]; previous == 0 || wake < previous {
					s.activityTimers[id] = wake
				}
			}
		}
	}
}

func (h *StreamHub) scheduledWaitProtected(key, executionID string, now time.Time) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	s := h.pendingSessions[key]
	if s == nil || !s.Active || s.Finishing || s.ExecutionID != executionID {
		return false
	}
	for _, wake := range s.activityTimers {
		if now.Before(time.UnixMilli(wake).Add(scheduledWaitGrace)) {
			return true
		}
	}
	return false
}

func (step replayStep) stamp(payload map[string]any) {
	if step.activity == nil {
		return
	}
	payload["activity"] = *step.activity
	payload["execution_id"] = step.executionID
	payload["turn_id"] = step.turnID
	payload["revision"] = step.revision
	payload["epoch"] = step.epoch
}
