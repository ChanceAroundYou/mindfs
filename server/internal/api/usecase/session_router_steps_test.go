package usecase

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/preferences"
	"mindfs/server/internal/session"
)

type routerStepCall struct{ kind, rootID, sessionKey, turnID, identity, summary string }
type recordingRouterSteps struct {
	calls        []routerStepCall
	err          error
	toolAttempts int
}

func (r *recordingRouterSteps) RecordRouterToolStep(_ context.Context, rootID, sessionKey, turnID, callID string, _ int, summary string) error {
	r.toolAttempts++
	if r.err != nil {
		return r.err
	}
	for _, call := range r.calls {
		if call.kind == "tool" && call.rootID == rootID && call.sessionKey == sessionKey && call.turnID == turnID && call.identity == callID {
			return nil
		}
	}
	r.calls = append(r.calls, routerStepCall{kind: "tool", rootID: rootID, sessionKey: sessionKey, turnID: turnID, identity: callID, summary: summary})
	return nil
}
func (r *recordingRouterSteps) RecordRouterFileStep(_ context.Context, rootID, sessionKey, turnID, path string, _ int, summary string) error {
	if r.err != nil {
		return r.err
	}
	for _, call := range r.calls {
		if call.kind == "file" && call.rootID == rootID && call.sessionKey == sessionKey && call.turnID == turnID && call.identity == path {
			return nil
		}
	}
	r.calls = append(r.calls, routerStepCall{kind: "file", rootID: rootID, sessionKey: sessionKey, turnID: turnID, identity: path, summary: summary})
	return nil
}

type routerStepsRegistry struct {
	root    fs.RootInfo
	manager *session.Manager
	pool    *agent.Pool
}

func (r *routerStepsRegistry) GetRoot(id string) (fs.RootInfo, error) {
	if id != r.root.ID {
		return fs.RootInfo{}, errors.New("root not found")
	}
	return r.root, nil
}
func (r *routerStepsRegistry) GetSessionManager(id string) (*session.Manager, error) {
	if id != r.root.ID {
		return nil, errors.New("root not found")
	}
	return r.manager, nil
}
func (r *routerStepsRegistry) UpsertRoot(string) (fs.RootInfo, error) { return r.root, nil }
func (r *routerStepsRegistry) RemoveRoot(string) (fs.RootInfo, error) { return r.root, nil }
func (r *routerStepsRegistry) RenameRoot(string, string, string) (fs.RootInfo, error) {
	return r.root, nil
}
func (r *routerStepsRegistry) UpdateDisplayName(string, string) (fs.RootInfo, error) {
	return r.root, nil
}
func (r *routerStepsRegistry) ListRoots() []fs.RootInfo           { return []fs.RootInfo{r.root} }
func (r *routerStepsRegistry) GetAgentPool() *agent.Pool          { return r.pool }
func (r *routerStepsRegistry) GetPreferences() *preferences.Store { return nil }
func (r *routerStepsRegistry) GetExternalSessionImporter(string) (agenttypes.ExternalSessionImporter, error) {
	return nil, nil
}
func (r *routerStepsRegistry) GetProber() *agent.Prober                 { return nil }
func (r *routerStepsRegistry) GetCandidateRegistry() *CandidateRegistry { return nil }
func (r *routerStepsRegistry) GetFileWatcher(string, *session.Manager) (*fs.SharedFileWatcher, error) {
	return nil, nil
}
func (r *routerStepsRegistry) ReleaseFileWatcher(string, string) {}

func TestSendMessageRecordsRouterStepsFromRealAgentCallback(t *testing.T) {
	rootPath := t.TempDir()
	root, err := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json")).Upsert(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	manager := session.NewManager(root)
	current, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Name: "Router callback", Agent: "claude-test"})
	if err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(t.TempDir(), "claude-stub.sh")
	const callID = "toolu_router_callback_42"
	const target = "src/router-step.txt"
	// 应答任意数量的 control_request（init、set_model 等），首个其他行视为 prompt；
	// 环境里配了默认模型时 SDK 会在打开会话时追加 set_model，只答首个请求会永久挂起。
	script := `#!/bin/sh
i=0
while IFS= read -r line && [ "$i" -lt 20 ]; do
  case "$line" in
    *'"type":"control_request"'*)
      request_id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{}}}\n' "$request_id"
      ;;
    *) break ;;
  esac
  i=$((i+1))
done
`
	script += fmt.Sprintf("printf '%%s\\n' '%s'\n", `{"type":"assistant","message":{"id":"msg-tool","content":[{"type":"tool_use","id":"`+callID+`","name":"Edit","input":{"file_path":"`+target+`","new_string":"changed"}}],"model":"claude-test"}}`)
	script += fmt.Sprintf("printf '%%s\\n' '%s'\n", `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"`+callID+`","content":"updated","is_error":false}]},"parent_tool_use_id":"`+callID+`","tool_use_result":{"content":"updated","is_error":false}}`)
	script += `printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"done","session_id":"sdk-session"}'
`
	if err := os.WriteFile(cli, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	runtimeRoot := filepath.Join(rootPath, ".worktree", "task-router-test")
	if err := os.MkdirAll(filepath.Dir(filepath.Join(runtimeRoot, target)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeRoot, target), []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude-test", Protocol: agent.ProtocolClaudeSDK, Command: cli}}})
	defer pool.CloseAll()
	recorder := &recordingRouterSteps{}
	service := &Service{Registry: &routerStepsRegistry{root: root, manager: manager, pool: pool}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var turnID string
	err = service.SendMessage(ctx, SendMessageInput{RootID: root.ID, Key: current.Key, Agent: "claude-test", Content: "edit the file", Router: recorder, RuntimeRootPath: runtimeRoot, OnStart: func(start MessageStart) { turnID = start.MindFSID }})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if turnID == "" {
		t.Fatal("empty persisted turn ID")
	}
	want := []routerStepCall{{kind: "tool", rootID: root.ID, sessionKey: current.Key, turnID: turnID, identity: callID, summary: filepath.Base(target)}, {kind: "file", rootID: root.ID, sessionKey: current.Key, turnID: turnID, identity: filepath.Join(runtimeRoot, target), summary: filepath.Base(target)}}
	if recorder.toolAttempts < 2 {
		t.Fatalf("ToolCall callbacks = %d, want creation and completion", recorder.toolAttempts)
	}
	if len(recorder.calls) != len(want) {
		t.Fatalf("calls=%#v want=%#v", recorder.calls, want)
	}
	for i := range want {
		if recorder.calls[i] != want[i] {
			t.Fatalf("call[%d]=%#v want=%#v", i, recorder.calls[i], want[i])
		}
	}
}

func TestRecordRouterStepsFromAgentEventUsesTurnCallAndCanonicalPaths(t *testing.T) {
	rec := &recordingRouterSteps{}
	call := agenttypes.ToolCall{CallID: "call-7", Title: "edit files", Status: "complete", Kind: agenttypes.ToolKindEdit, Locations: []agenttypes.ToolCallLocation{{Path: "src/a.go"}, {Path: "src/b.go"}}}
	recordRouterStepsFromAgentEvent(context.Background(), SendMessageInput{RootID: "root-1", Router: rec}, "session-1", "turn-9", "/repo", "/repo/.worktree/task-x", agenttypes.Event{Type: agenttypes.EventTypeToolUpdate, Data: call})
	want := []routerStepCall{{kind: "tool", rootID: "root-1", sessionKey: "session-1", turnID: "turn-9", identity: "call-7", summary: "edit files"}, {kind: "file", rootID: "root-1", sessionKey: "session-1", turnID: "turn-9", identity: "/repo/.worktree/task-x/src/a.go", summary: "edit files"}, {kind: "file", rootID: "root-1", sessionKey: "session-1", turnID: "turn-9", identity: "/repo/.worktree/task-x/src/b.go", summary: "edit files"}}
	if len(rec.calls) != len(want) {
		t.Fatalf("calls=%#v", rec.calls)
	}
	for i := range want {
		if rec.calls[i] != want[i] {
			t.Fatalf("call[%d]=%#v want=%#v", i, rec.calls[i], want[i])
		}
	}
}
func TestRecordRouterStepsFromAgentEventIsIdempotentOnDuplicateToolUpdates(t *testing.T) {
	rec := &recordingRouterSteps{}
	call := agenttypes.ToolCall{CallID: "call-7", Title: "edit file", Status: "complete", Kind: agenttypes.ToolKindEdit, Locations: []agenttypes.ToolCallLocation{{Path: "src/a.go"}}}
	ev := agenttypes.Event{Type: agenttypes.EventTypeToolUpdate, Data: call}
	in := SendMessageInput{RootID: "root-1", Router: rec}
	recordRouterStepsFromAgentEvent(context.Background(), in, "session-1", "turn-9", "/repo", "/repo", ev)
	recordRouterStepsFromAgentEvent(context.Background(), in, "session-1", "turn-9", "/repo", "/repo", ev)
	if len(rec.calls) != 2 || rec.calls[0].kind != "tool" || rec.calls[1].kind != "file" || rec.calls[0].identity != "call-7" || rec.calls[1].identity != "src/a.go" {
		t.Fatalf("calls=%#v", rec.calls)
	}
}
func TestRecordRouterStepsFromAgentEventContinuesAfterRecorderFailure(t *testing.T) {
	rec := &recordingRouterSteps{err: errors.New("storage unavailable")}
	call := agenttypes.ToolCall{CallID: "call-7", Title: "edit files", Status: "complete", Kind: agenttypes.ToolKindEdit, Locations: []agenttypes.ToolCallLocation{{Path: "src/a.go"}, {Path: "src/b.go"}}}
	recordRouterStepsFromAgentEvent(context.Background(), SendMessageInput{RootID: "root-1", Router: rec}, "session-1", "turn-9", "/repo", "/repo", agenttypes.Event{Type: agenttypes.EventTypeToolUpdate, Data: call})
	if len(rec.calls) != 0 {
		t.Fatalf("calls=%#v", rec.calls)
	}
}
func TestRecordRouterStepsFromAgentEventSkipsFilesForReadTool(t *testing.T) {
	rec := &recordingRouterSteps{}
	call := agenttypes.ToolCall{CallID: "call-read", Title: "read", Status: "complete", Kind: agenttypes.ToolKindRead, Locations: []agenttypes.ToolCallLocation{{Path: "src/a.go"}}}
	recordRouterStepsFromAgentEvent(context.Background(), SendMessageInput{RootID: "root-1", Router: rec}, "session-1", "turn-9", "/repo", "/repo", agenttypes.Event{Type: agenttypes.EventTypeToolCall, Data: call})
	if len(rec.calls) != 1 || rec.calls[0].kind != "tool" || rec.calls[0].identity != "call-read" {
		t.Fatalf("calls=%#v", rec.calls)
	}
}
