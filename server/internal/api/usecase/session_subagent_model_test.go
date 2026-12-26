package usecase

import (
	"context"
	types "mindfs/server/internal/agent/types"
	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
	"testing"
)

type childModels struct {
	types.Session
	selector, reported string
}

func (m *childModels) SubagentSelector(id, task string) string {
	if id == "tool" {
		return m.selector
	}
	return ""
}
func (m *childModels) SubagentModel(id, task string) string {
	if id == "tool" {
		return m.reported
	}
	return ""
}
func TestClaudeSubagentSelectorAndReportedModel(t *testing.T) {
	ctx := context.Background()
	manager := session.NewManager(rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir()))
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Model: "fable"})
	if err != nil {
		t.Fatal(err)
	}
	parentRuntime := new(childModels)
	var child *session.Session
	router := newClaudeSubagentRouter(subagentSessionInput{ParentRuntime: parentRuntime, Manager: manager, Parent: parent, Agent: "claude", Model: "fable", Effort: "high", FastService: "on", OnCreated: func(c *session.Session) { child = c }})
	router.Handle(ctx, types.Event{Type: types.EventTypeMessageChunk, Data: types.MessageChunk{ParentToolUseID: "tool", Content: "report"}})
	if child == nil || child.Model != "" {
		t.Fatal("missing child or inherited parent model")
	}
	parentRuntime.selector = "haiku"
	parentRuntime.reported = "Qwen4-35B-A3B"
	router.FinishAll()
	got, err := manager.Get(ctx, child.Key, 0)
	if err != nil || len(got.Exchanges) != 1 {
		t.Fatalf("child persisted: %v", err)
	}
	ex := got.Exchanges[0]
	if got.Model != "haiku" || ex.Model != "haiku" || ex.ModelDisplayName != "Qwen4-35B-A3B" || ex.Effort != "" || ex.FastService != "" {
		t.Fatalf("wrong child metadata: %+v", ex)
	}
	if parent.Model != "fable" {
		t.Fatal("changed parent")
	}
}

func TestClaudeChildModelViewIsReadOnly(t *testing.T) {
	old := &session.Session{Model: "fable", Exchanges: []session.Exchange{
		{Agent: "claude", Role: "agent", Model: "fable", Effort: "high"},
		{Agent: "claude", Role: "agent", Model: "haiku", ModelDisplayName: "known"},
	}}
	got := childModelView(old, "haiku", "Qwen4-35B-A3B")
	if got.Model != "haiku" || got.Exchanges[0].ModelDisplayName != "Qwen4-35B-A3B" || got.Exchanges[0].Effort != "" || got.Exchanges[1].ModelDisplayName != "known" || old.Model != "fable" || old.Exchanges[0].ModelDisplayName != "" {
		t.Fatal("incorrect child history or mutated cache")
	}
}

func TestClaudeTaskShowsReportedModel(t *testing.T) {
	in := subagentSessionInput{ParentRuntime: &childModels{selector: "haiku", reported: "Qwen4-35B-A3B"}, Model: "fable"}
	meta := map[string]any{"parentToolUseId": "tool", "taskId": "child", "subtype": "task_notification"}
	update := types.Event{Type: types.EventTypeToolUpdate, Data: types.ToolCall{Kind: types.ToolKindTask, RawType: "claude_task", Meta: meta}}
	got := in.withClaudeTaskModel(update).Data.(types.ToolCall)
	if got.Meta["model"] != "haiku" || got.Meta["modelDisplayName"] != "Qwen4-35B-A3B" || meta["model"] != nil {
		t.Fatalf("unexpected task: %+v", got)
	}
}
