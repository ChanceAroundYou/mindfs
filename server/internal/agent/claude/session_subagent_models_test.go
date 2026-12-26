package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

func TestSubagentModelsUseOnlyMatchingChildAndResolvedSelector(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	root := "/project"
	base := filepath.Join(config, "projects", claudeProjectDirName(root))
	if err := os.MkdirAll(filepath.Join(base, "parent", "subagents"), 0700); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(base, "parent.jsonl")
	first := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"call-a","name":"Agent","input":{"model":"sonnet"}},{"type":"tool_use","id":"call-b","name":"Task","input":{"model":"opus"}}]}}` + "\n" +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"call-b"}]},"toolUseResult":{"agentId":"task-b","resolvedModel":"opus"}}` + "\n" +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"call-a"}]},"toolUseResult":{"agentId":"task-a","resolvedModel":"haiku"}}` + "\n"
	if err := os.WriteFile(parent, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	write := func(task, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(base, "parent", "subagents", "agent-"+task+".jsonl"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("task-a", `{"type":"assistant","agentId":"task-b","message":{"model":"wrong-child"}}`+"\n"+`{"type":"assistant","agentId":"task-a","message":{"model":"Qwen4-35B-A3B"}}`+"\n")
	write("task-b", `{"type":"assistant","agentId":"task-b","message":{"model":"other-model"}}`+"\n")
	selector, model := ReadSubagentModels(root, "parent", "call-a")
	if selector != "haiku" || model != "Qwen4-35B-A3B" {
		t.Fatalf("got %q %q", selector, model)
	}
	if _, model = readSubagentModels(filepath.Join(config, "projects"), root, "parent", "call-a", "task-b", true); model != "" {
		t.Fatalf("wrong task mapped: %q", model)
	}
	selector, model = ReadSubagentModels(root, "parent", "call-b")
	if selector != "opus" || model != "other-model" {
		t.Fatalf("other call got %q %q", selector, model)
	}
	if _, model = ReadSubagentModels(root, "parent", "missing"); model != "" {
		t.Fatalf("missing call got %q", model)
	}
	if _, model = ReadSubagentModels(root, "../parent", "call-a"); model != "" {
		t.Fatalf("path traversal returned %q", model)
	}
}

func TestSubagentModelFromMessageStartAndSelector(t *testing.T) {
	s := &session{}
	parent := "call-a"
	s.dispatchMessage(claudeagent.PartialAssistantMessage{ParentToolUseID: &parent, Event: json.RawMessage(`{"type":"message_start","message":{"model":"Qwen4-35B-A3B"}}`)})
	s.dispatchMessage(claudeagent.PartialAssistantMessage{Event: json.RawMessage(`{"type":"message_start","message":{"model":"parent-model"}}`)})
	if got := s.SubagentModel(parent, ""); got != "Qwen4-35B-A3B" {
		t.Fatalf("model = %q", got)
	}
	if got := s.SubagentModel("call-b", ""); got != "" {
		t.Fatalf("other agent inherited model %q", got)
	}
	msg := claudeagent.AssistantMessage{}
	msg.Message.Content = []claudeagent.ContentBlock{{Type: "tool_use", ID: "call-a", Name: "Agent", Input: json.RawMessage(`{"model":"haiku"}`)}}
	s.handleAssistantMessage(msg, false)
	if got := s.SubagentSelector(parent, ""); got != "haiku" {
		t.Fatalf("selector = %q", got)
	}
	if got := s.SubagentSelector("call-b", ""); got != "" {
		t.Fatalf("other agent inherited selector %q", got)
	}
	s.handleUserMessage(claudeagent.UserMessage{ParentToolUseID: &parent, ToolUseResult: map[string]any{"resolvedModel": "sonnet"}})
	if got := s.SubagentSelector(parent, ""); got != "sonnet" {
		t.Fatalf("resolved selector = %q", got)
	}
}

func TestReadSubagentModelsAppendedResult(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	root := "/project"
	base := filepath.Join(config, "projects", claudeProjectDirName(root))
	if err := os.MkdirAll(filepath.Join(base, "parent", "subagents"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "parent.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"call","name":"Agent","input":{"model":"sonnet"}}]}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if selector, model := ReadSubagentModels(root, "parent", "call"); selector != "sonnet" || model != "" {
		t.Fatalf("before: %q %q", selector, model)
	}
	if err := os.WriteFile(filepath.Join(base, "parent", "subagents", "agent-child.jsonl"), []byte(`{"type":"assistant","agentId":"child","message":{"model":"resolved"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"call"}]},"toolUseResult":{"agentId":"child","resolvedModel":"haiku"}}` + "\n")
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	if selector, model := ReadSubagentModels(root, "parent", "call"); selector != "haiku" || model != "resolved" {
		t.Fatalf("after: %q %q", selector, model)
	}
}
