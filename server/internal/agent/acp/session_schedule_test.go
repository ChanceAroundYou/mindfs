package acp

import (
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	types "mindfs/server/internal/agent/types"
)

func TestScheduleTrackerUsesExplicitRunningAndMergesByCallID(t *testing.T) {
	tracker := newScheduleTracker()
	initial := SessionUpdate{Type: UpdateTypeToolCall, Raw: acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
		ToolCallId: "one", Title: "Run schedule", RawInput: map[string]any{"DurationSeconds": float64(180), "Prompt": "secret"},
	}}}
	first := tracker.apply(initial, convertEvent(initial, nil)).Data.(types.ToolCall)
	if first.Meta != nil {
		t.Fatalf("missing status must not start timer: %#v", first.Meta)
	}
	running := SessionUpdate{Type: UpdateTypeToolUpdate, Raw: acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
		ToolCallId: "one", Status: acpsdk.Ptr(acpsdk.ToolCallStatusInProgress),
	}}}
	got := tracker.apply(running, convertEvent(running, nil)).Data.(types.ToolCall)
	wake, ok := got.Meta["wake_at_ms"].(int64)
	if !ok || got.Status != "running" || wake < time.Now().Add(179*time.Second).UnixMilli() || len(got.Meta) != 1 {
		t.Fatalf("running = %#v", got)
	}
	patch := running
	patch.Raw.ToolCallUpdate = &acpsdk.SessionToolCallUpdate{ToolCallId: "one"}
	got = tracker.apply(patch, convertEvent(patch, nil)).Data.(types.ToolCall)
	if got.Meta["wake_at_ms"] != wake {
		t.Fatalf("patch restarted timer: %#v", got)
	}
	other := patch
	other.Raw.ToolCallUpdate = &acpsdk.SessionToolCallUpdate{ToolCallId: "other", Status: acpsdk.Ptr(acpsdk.ToolCallStatusInProgress)}
	if got := tracker.apply(other, convertEvent(other, nil)).Data.(types.ToolCall); got.Meta != nil {
		t.Fatalf("cross-call timer: %#v", got)
	}
	terminal := patch
	terminal.Raw.ToolCallUpdate = &acpsdk.SessionToolCallUpdate{ToolCallId: "one", Status: acpsdk.Ptr(acpsdk.ToolCallStatusCompleted)}
	if got := tracker.apply(terminal, convertEvent(terminal, nil)).Data.(types.ToolCall); got.Status != "complete" || got.Meta != nil {
		t.Fatalf("terminal: %#v", got)
	}
}

func TestScheduleTrackerRejectsUnprovenOrInvalid(t *testing.T) {
	for _, tc := range []struct {
		name      string
		title     string
		seconds   any
		status    acpsdk.ToolCallStatus
		synthetic bool
	}{
		{"permission", "Run schedule", 180, acpsdk.ToolCallStatusInProgress, true},
		{"pending", "Run schedule", 180, acpsdk.ToolCallStatusPending, false},
		{"historical", "Run schedule", 180, acpsdk.ToolCallStatusCompleted, false},
		{"ordinary", "Schedule", 180, acpsdk.ToolCallStatusInProgress, false},
		{"text", "Run schedule", "180 seconds", acpsdk.ToolCallStatusInProgress, false},
		{"negative", "Run schedule", -1, acpsdk.ToolCallStatusInProgress, false},
		{"unbounded", "Run schedule", 86401, acpsdk.ToolCallStatusInProgress, false},
		{"fraction", "Run schedule", 1.5, acpsdk.ToolCallStatusInProgress, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			update := SessionUpdate{Type: UpdateTypeToolCall, PermissionSynthetic: tc.synthetic, Raw: acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{ToolCallId: "one", Title: tc.title, Status: tc.status, RawInput: map[string]any{"DurationSeconds": tc.seconds}}}}
			got := newScheduleTracker().apply(update, convertEvent(update, nil)).Data.(types.ToolCall)
			if got.Meta != nil {
				t.Fatalf("unexpected meta: %#v", got.Meta)
			}
		})
	}
}

func TestACPToolUpdatePreservesStatus(t *testing.T) {
	for _, tc := range []struct {
		status *acpsdk.ToolCallStatus
		want   string
	}{
		{nil, ""}, {acpsdk.Ptr(acpsdk.ToolCallStatusPending), "pending"}, {acpsdk.Ptr(acpsdk.ToolCallStatusInProgress), "running"}, {acpsdk.Ptr(acpsdk.ToolCallStatusCompleted), "complete"}, {acpsdk.Ptr(acpsdk.ToolCallStatusFailed), "failed"},
	} {
		update := SessionUpdate{Type: UpdateTypeToolUpdate, Raw: acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{ToolCallId: "x", Status: tc.status}}}
		if got := convertEvent(update, nil).Data.(types.ToolCall).Status; got != tc.want {
			t.Fatalf("status = %q want %q", got, tc.want)
		}
	}
}
