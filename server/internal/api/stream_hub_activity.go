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
	Kind               string `json:"kind"`
	WakeAtMS           int64  `json:"wake_at_ms,omitempty"`
	SubagentDispatched bool   `json:"subagent_dispatched,omitempty"`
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
	for _, dispatched := range s.activityAGYDispatches {
		if dispatched {
			activity.SubagentDispatched = true
			break
		}
	}
	// Foreground tools take precedence, while timers remain tracked for the watchdog.
	foreground := false
	for id, running := range s.activityRunning {
		if running && s.activityTimers[id] == 0 {
			foreground = true
			activity.Kind = "tool"
			if s.activitySubagents[id] {
				activity.Kind = "subagent"
				return activity
			}
		}
	}
	if foreground {
		return activity
	}
	for _, wake := range s.activityTimers {
		if s.activityUpdatedAt.After(time.UnixMilli(wake)) {
			continue
		}
		if activity.Kind != "scheduled_wait" || wake < activity.WakeAtMS {
			activity.Kind, activity.WakeAtMS = "scheduled_wait", wake
		}
	}
	if activity.Kind == "scheduled_wait" {
		return activity
	}
	if activity.Kind == "waiting" && activity.SubagentDispatched {
		activity.Kind = "subagent_dispatched"
	}
	return activity
}

func activityChildOwned(data any) bool {
	switch value := data.(type) {
	case agenttypes.ThoughtChunk:
		return strings.TrimSpace(value.ParentToolUseID) != "" || strings.TrimSpace(value.TaskID) != ""
	case agenttypes.MessageChunk:
		return strings.TrimSpace(value.ParentToolUseID) != "" || strings.TrimSpace(value.TaskID) != ""
	case agenttypes.MessageCorrection:
		return strings.TrimSpace(value.ParentToolUseID) != "" || strings.TrimSpace(value.TaskID) != ""
	case agenttypes.MessageDone:
		return strings.TrimSpace(value.ParentToolUseID) != "" || strings.TrimSpace(value.TaskID) != ""
	case agenttypes.ToolCall:
		parent, _ := value.Meta["parentToolUseId"].(string)
		return strings.TrimSpace(parent) != ""
	default:
		return false
	}
}

func activityToolIsSubagent(call agenttypes.ToolCall) bool {
	if subagentType, _ := call.Meta["subagentType"].(string); strings.TrimSpace(subagentType) != "" {
		return true
	}
	rawType, _ := call.Meta["rawType"].(string)
	tool, _ := call.Meta["tool"].(string)
	if !strings.EqualFold(strings.TrimSpace(rawType), "collabToolCall") {
		return false
	}
	switch strings.TrimSpace(tool) {
	case "spawnAgent", "wait":
		return true
	default:
		return false
	}
}

func (s *SessionPendingState) observeActivity(event StreamEvent) {
	if !s.Active || s.Finishing || (event.MindFSID != "" && s.MindFSID != event.MindFSID) {
		return
	}
	switch event.Type {
	case "thought_chunk":
		if activityChildOwned(event.Data) {
			return
		}
		s.activityUpdatedAt = time.Now()
		s.Activity = SessionActivity{Kind: "thinking"}
	case "message_chunk":
		if activityChildOwned(event.Data) {
			return
		}
		s.activityUpdatedAt = time.Now()
		s.Activity = SessionActivity{Kind: "generating"}
	case "message_correction":
		if activityChildOwned(event.Data) {
			return
		}
		if _, ok := event.Data.(agenttypes.MessageCorrection); !ok {
			return
		}
		s.activityUpdatedAt = time.Now()
		s.Activity = SessionActivity{Kind: "generating"}
	case "message_done":
		if activityChildOwned(event.Data) {
			return
		}
		s.activityUpdatedAt = time.Now()
		s.Activity = SessionActivity{Kind: "waiting"}
	case "tool_call", "tool_call_update":
		call, ok := event.Data.(agenttypes.ToolCall)
		if !ok {
			return
		}
		if activityChildOwned(call) {
			return
		}
		id := strings.TrimSpace(call.CallID)
		if id == "" {
			return
		}
		status := strings.ToLower(strings.TrimSpace(call.Status))
		if status == "" {
			if running, exists := s.activityRunning[id]; !exists || !running {
				return
			}
		} else if status == "running" || status == "in_progress" {
			if running, exists := s.activityRunning[id]; exists && !running {
				return
			}
			if s.activityRunning == nil {
				s.activityRunning = make(map[string]bool)
			}
			wasRunning := s.activityRunning[id]
			s.activityRunning[id] = true
			if dispatch, _ := call.Meta["agy_subagent_dispatch"].(bool); dispatch && s.User != nil && s.User.Agent == "antigravity" {
				if s.activityAGYDispatches == nil {
					s.activityAGYDispatches = make(map[string]bool)
				}
				if _, exists := s.activityAGYDispatches[id]; !exists {
					s.activityAGYDispatches[id] = false
				}
			}
			if s.activitySubagents == nil {
				s.activitySubagents = make(map[string]bool)
			}
			if activityToolIsSubagent(call) || !wasRunning {
				s.activitySubagents[id] = activityToolIsSubagent(call)
			}
			s.activityCallID = id
			s.activityUpdatedAt = time.Now()
			s.Activity = SessionActivity{Kind: "tool"}
		} else if status == "complete" || status == "completed" || status == "failed" || status == "cancelled" || status == "canceled" {
			if _, candidate := s.activityAGYDispatches[id]; candidate && s.activityRunning[id] && (status == "complete" || status == "completed") {
				s.activityAGYDispatches[id] = true
			}
			if status == "failed" || status == "cancelled" || status == "canceled" {
				delete(s.activityAGYDispatches, id)
			}
			if s.activityRunning == nil {
				s.activityRunning = make(map[string]bool)
			}
			s.activityRunning[id] = false
			delete(s.activitySubagents, id)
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
