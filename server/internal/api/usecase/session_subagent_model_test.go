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
	selector string
}

func (m *childModels) SubagentSelector(id, task string) string {
	if id == "tool" {
		return m.selector
	}
	return ""
}
func TestClaudeSubagentSelectorOnly(t *testing.T) {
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

	router.FinishAll()
	got, err := manager.Get(ctx, child.Key, 0)
	if err != nil || len(got.Exchanges) != 1 {
		t.Fatalf("child persisted: %v", err)
	}
	ex := got.Exchanges[0]
	if got.Model != "haiku" || ex.Model != "haiku" || ex.ModelDisplayName != "" || ex.Effort != "" || ex.FastService != "" {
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
	got := childModelView(old, "haiku")
	if got.Model != "haiku" || got.Exchanges[0].ModelDisplayName != "" || got.Exchanges[0].Effort != "" || got.Exchanges[1].ModelDisplayName != "" || old.Model != "fable" || old.Exchanges[0].ModelDisplayName != "" {
		t.Fatal("incorrect child history or mutated cache")
	}
}

func TestClaudeTaskShowsSelectorOnly(t *testing.T) {
	in := subagentSessionInput{ParentRuntime: &childModels{selector: "haiku"}, Model: "fable"}
	meta := map[string]any{"parentToolUseId": "tool", "taskId": "child", "subtype": "task_notification"}
	update := types.Event{Type: types.EventTypeToolUpdate, Data: types.ToolCall{Kind: types.ToolKindTask, RawType: "claude_task", Meta: meta}}
	got := in.withClaudeTaskModel(update).Data.(types.ToolCall)
	if got.Meta["model"] != "haiku" || got.Meta["modelDisplayName"] != nil || meta["model"] != nil {
		t.Fatalf("unexpected task: %+v", got)
	}
}
