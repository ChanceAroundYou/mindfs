package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

func TestSubagentSelector(t *testing.T) {
	s := &session{}
	parent := "call-a"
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

func TestReadSubagentSelectorAppendedResult(t *testing.T) {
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
	if selector := ReadSubagentSelector(root, "parent", "call"); selector != "sonnet" {
		t.Fatalf("before: %q", selector)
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
	if selector := ReadSubagentSelector(root, "parent", "call"); selector != "haiku" {
		t.Fatalf("after: %q", selector)
	}
}
