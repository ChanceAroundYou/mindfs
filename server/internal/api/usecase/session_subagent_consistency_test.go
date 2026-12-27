package usecase

import (
	"context"
	"testing"

	types "mindfs/server/internal/agent/types"
)

func TestClaudeSubagentTerminalDoesNotRepeatBodyOrDone(t *testing.T) {
	done := 0
	router, manager, _ := newClaudeSubagentTestRouter(t, func(_ string, event types.Event) {
		if event.Type == types.EventTypeMessageDone {
			done++
		}
	})
	ctx := context.Background()
	for _, part := range []string{"full", " ", "report"} {
		router.Handle(ctx, types.Event{Type: types.EventTypeMessageChunk, Data: types.MessageChunk{ParentToolUseID: "call", Content: part}})
	}
	child := router.find(claudeSubagentRef{ParentToolUseID: "call"})
	notification := types.Event{Type: types.EventTypeToolUpdate, Data: types.ToolCall{RawType: "claude_task", Meta: map[string]any{"parentToolUseId": "call", "subtype": "task_notification", "summary": "full report"}}}
	if router.Handle(ctx, notification) {
		t.Fatal("parent card consumed")
	}
	if router.Handle(ctx, notification) {
		t.Fatal("parent card consumed on repeat")
	}
	got, err := manager.Get(ctx, child.key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Exchanges) != 1 || got.Exchanges[0].LegacyContent != "full report" || done != 1 {
		t.Fatalf("exchanges=%+v done=%d", got.Exchanges, done)
	}
}

func TestClaudeSubagentTerminalReportAfterProgress(t *testing.T) {
	router, manager, _ := newClaudeSubagentTestRouter(t, nil)
	ctx := context.Background()
	router.Handle(ctx, types.Event{Type: types.EventTypeToolCall, Data: types.ToolCall{CallID: "inner", RawType: "tool_use", Meta: map[string]any{"parentToolUseId": "call", "subagentType": "Explore"}}})
	child := router.find(claudeSubagentRef{ParentToolUseID: "call"})
	if child == nil {
		t.Fatal("child missing")
	}
	router.Handle(ctx, types.Event{Type: types.EventTypeToolUpdate, Data: types.ToolCall{RawType: "subagent_result", Content: []types.ToolCallContentItem{{Type: "text", Text: "full report"}}, Meta: map[string]any{"parentToolUseId": "call"}}})
	got, err := manager.Get(ctx, child.key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Exchanges) != 1 || got.Exchanges[0].LegacyContent != "full report" {
		t.Fatalf("exchanges=%+v", got.Exchanges)
	}
}

func TestClaudeChildCorrectionStaysInChildAndSealsOnce(t *testing.T) {
	router, manager, _ := newClaudeSubagentTestRouter(t, nil)
	ctx := context.Background()
	for _, e := range []types.Event{
		{Type: types.EventTypeMessageChunk, Data: types.MessageChunk{ItemID: "a", ParentToolUseID: "child", Content: "ABDE"}},
		{Type: types.EventTypeMessageCorrection, Data: types.MessageCorrection{ItemID: "a", ParentToolUseID: "child", Previous: "ABDE", Content: "ABCDE"}},
	} {
		if !router.Handle(ctx, e) {
			t.Fatalf("%s leaked to parent", e.Type)
		}
	}
	child := router.find(claudeSubagentRef{ParentToolUseID: "child"})
	router.Handle(ctx, types.Event{Type: types.EventTypeToolUpdate, Data: types.ToolCall{RawType: "claude_task", Meta: map[string]any{"parentToolUseId": "child", "subtype": "task_notification", "summary": "ABCDE"}}})
	got, err := manager.Get(ctx, child.key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Exchanges) != 1 || got.Exchanges[0].LegacyContent != "ABCDE" {
		t.Fatalf("child history: %+v", got.Exchanges)
	}
}
