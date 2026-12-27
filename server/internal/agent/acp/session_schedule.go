package acp

import (
	"encoding/json"
	"math"
	"sync"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	types "mindfs/server/internal/agent/types"
)

func acpToolStatus(status acpsdk.ToolCallStatus) string {
	switch status {
	case acpsdk.ToolCallStatusInProgress:
		return "running"
	case acpsdk.ToolCallStatusCompleted:
		return "complete"
	case acpsdk.ToolCallStatusFailed:
		return "failed"
	default:
		return string(status)
	}
}

type scheduleCall struct {
	title   string
	seconds int64
	started time.Time
}

type scheduleTracker struct {
	mu    sync.Mutex
	calls map[string]scheduleCall
}

func newScheduleTracker() *scheduleTracker {
	return &scheduleTracker{calls: make(map[string]scheduleCall)}
}

// Raw input is inspected locally; only the bounded deadline leaves the adapter.
func (t *scheduleTracker) apply(update SessionUpdate, ev types.Event) types.Event {
	if update.PermissionSynthetic {
		return ev
	}
	call, ok := ev.Data.(types.ToolCall)
	if !ok || call.CallID == "" {
		return ev
	}
	var title string
	var input any
	var status acpsdk.ToolCallStatus
	if raw := update.Raw.ToolCall; raw != nil {
		title, input, status = raw.Title, raw.RawInput, raw.Status
	} else if raw := update.Raw.ToolCallUpdate; raw != nil {
		if raw.Title != nil {
			title = *raw.Title
		}
		input = raw.RawInput
		if raw.Status != nil {
			status = *raw.Status
		}
	} else {
		return ev
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if status == acpsdk.ToolCallStatusCompleted || status == acpsdk.ToolCallStatusFailed {
		delete(t.calls, call.CallID)
		return ev
	}
	state := t.calls[call.CallID]
	if title != "" {
		state.title = title
	}
	if data, ok := normalizeACPValue(input).(map[string]any); ok {
		if value, exists := data["DurationSeconds"]; exists {
			seconds, valid := scheduleInteger(value)
			if valid && seconds > 0 && seconds <= 86400 {
				state.seconds = seconds
			} else {
				state.seconds = 0
			}
		}
	}
	if status == acpsdk.ToolCallStatusPending {
		state.started = time.Time{}
	}
	if status == acpsdk.ToolCallStatusInProgress && state.started.IsZero() {
		state.started = time.Now()
	}
	// Bound memory for malformed streams that never send terminal updates.
	if len(t.calls) >= 1024 {
		clear(t.calls)
	}
	t.calls[call.CallID] = state
	if state.title == "Run schedule" && state.seconds > 0 && !state.started.IsZero() {
		wake := state.started.Add(time.Duration(state.seconds) * time.Second).UnixMilli()
		if wake > time.Now().UnixMilli() {
			if call.Meta == nil {
				call.Meta = make(map[string]any)
			}
			call.Meta["wake_at_ms"] = wake
			call.Status = "running"
			ev.Data = call
		}
	}
	return ev
}

func scheduleInteger(value any) (int64, bool) {
	switch v := value.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 86400 && math.Trunc(v) == v {
			return int64(v), true
		}
	case json.Number:
		i, err := v.Int64()
		return i, err == nil
	}
	return 0, false
}
