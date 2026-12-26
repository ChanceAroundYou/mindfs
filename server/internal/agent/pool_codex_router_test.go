package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/agent/types"
)

func codexRouterInput() types.OpenSessionInput {
	none := ""
	return types.OpenSessionInput{
		AgentName: "codex", SessionKey: "codex-router-1", Model: "gpt-6.3-astra", Effort: "low",
		DeveloperInstructions: "Only route the task.",
		Tools:                 []types.ToolSpec{{Name: "router_inspect_task", Description: "Inspect task", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}, Handler: func(context.Context, json.RawMessage) (string, error) { return "inspected", nil }}},
		ToolPolicy:            &types.ToolPolicy{DenyByDefault: true, AllowedTools: []string{types.RouterToolPrefix + "*"}, BuiltinTools: &none},
	}
}

func TestCodexRouterPoolPolicy(t *testing.T) {
	p := NewPool(Config{})
	defer p.CloseAll()
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("model_provider='llmux'\n[model_providers.llmux]\nwire_api='responses'\nenv_key='LLMUX_API_KEY'\nbase_url='http://127.0.0.1:1/v1'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	def := Definition{Env: map[string]string{"LLMUX_API_KEY": "fixture"}}
	valid, err := p.openSession(t.Context(), ProtocolCodexSDK, def, codexRouterInput(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = valid.Close()
	for name, change := range map[string]func(*types.OpenSessionInput){
		"absent":     func(in *types.OpenSessionInput) { in.ToolPolicy = nil },
		"permissive": func(in *types.OpenSessionInput) { in.ToolPolicy.DenyByDefault = false },
		"builtins":   func(in *types.OpenSessionInput) { in.ToolPolicy.BuiltinTools = nil },
		"denied": func(in *types.OpenSessionInput) {
			in.ToolPolicy.DisallowedTools = []string{types.RouterToolPrefix + in.Tools[0].Name}
		},
		"collision": func(in *types.OpenSessionInput) { in.Tools = append(in.Tools, in.Tools[0]) },
		"shell":     func(in *types.OpenSessionInput) { in.Tools[0].Name = "exec_command" },
		"channel":   func(in *types.OpenSessionInput) { in.SessionChannel = "ipc" },
		"no tools":  func(in *types.OpenSessionInput) { in.Tools = nil },
	} {
		in := codexRouterInput()
		change(&in)
		if _, err := p.openSession(t.Context(), ProtocolCodexSDK, def, in, nil); err == nil {
			t.Errorf("%s admitted", name)
		}
	}
	if _, err := p.openSession(t.Context(), ProtocolACP, Definition{}, codexRouterInput(), nil); err == nil {
		t.Fatal("ACP admitted")
	}
}

// Uses an actual app-server with an isolated local Responses fixture, never the user's provider.
func TestCodexRouterAppServer(t *testing.T) {
	path, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex app-server not installed")
	}
	var requests, calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Model string
			Tools []struct{ Name string }
			Input []struct {
				Type   string
				Output string
			}
		}
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer fixture" || json.Unmarshal(raw, &req) != nil || req.Model != "gpt-6.3-astra" || len(req.Tools) != 1 || req.Tools[0].Name != "router_inspect_task" || strings.Contains(string(raw), "additional_tools") || !strings.Contains(string(raw), "Only route the task.") || !strings.Contains(string(raw), "test brief") {
			t.Error("unexpected provider request or tool exposure")
			w.WriteHeader(400)
			return
		}
		item := `{"type":"function_call","name":"router_inspect_task","id":"fc_1","arguments":"{}","call_id":"call_a"}`
		if requests.Add(1) > 1 {
			if !strings.Contains(string(raw), "inspected") {
				t.Error("tool result missing")
			}
			item = `{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"task ready"}]}`
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: %s\n\n", `{"type":"response.created","response":{"id":"r1"}}`, `{"type":"response.output_item.done","item":`+item+`}`, `{"type":"response.completed","response":{"id":"r1","status":"completed","output":[`+item+`],"usage":{"input_tokens":20,"output_tokens":10,"total_tokens":30}}}`)
	}))
	defer mock.Close()
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(fmt.Sprintf("model_provider='llmux'\n[model_providers.llmux]\nname='fixture'\nwire_api='responses'\nenv_key='LLMUX_API_KEY'\nbase_url='%s/v1'\n", mock.URL)), 0600); err != nil {
		t.Fatal(err)
	}
	in := codexRouterInput()
	in.Tools[0].Handler = func(ctx context.Context, args json.RawMessage) (string, error) { calls.Add(1); return "inspected", nil }
	p := NewPool(Config{})
	defer p.CloseAll()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	sess, err := p.openSession(ctx, ProtocolCodexSDK, Definition{Command: path, Env: map[string]string{"LLMUX_API_KEY": "fixture"}}, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	guard := &recordingProcessGuard{}
	if err := attachSessionProcessID(guard, sess); err != nil {
		t.Fatal(err)
	}
	var text string
	var done types.MessageDone
	var updates int
	sess.OnUpdate(func(e types.Event) {
		switch e.Type {
		case types.EventTypeMessageChunk:
			text += e.Data.(types.MessageChunk).Content
		case types.EventTypeMessageDone:
			done = e.Data.(types.MessageDone)
		case types.EventTypeToolUpdate:
			if e.Data.(types.ToolCall).Meta["input"] != "{}" {
				t.Error("missing transcript input")
			}
			updates++
		}
	})
	if err := sess.SendMessage(ctx, "test brief"); err != nil {
		t.Fatal(err)
	}
	if text != "task ready" || updates != 1 || requests.Load() != 2 || calls.Load() != 1 || done.TokenUsage == nil || done.TokenUsage.InputTokens != 40 || done.TokenUsage.OutputTokens != 20 {
		t.Fatalf("text=%q updates=%d requests=%d calls=%d usage=%+v", text, updates, requests.Load(), calls.Load(), done.TokenUsage)
	}
	if len(guard.pids) != 1 || guard.pids[0] <= 0 {
		t.Error("missing process guard attachment")
	}
	if sess.SessionID() != "" {
		t.Error("ephemeral thread must not be resumed")
	}
	if err := sess.SendMessage(ctx, "stale"); err == nil {
		t.Fatal("one-turn runtime reused")
	}
}

func TestCodexRouterCannotReuseInteractiveSession(t *testing.T) {
	p := NewPool(Config{})
	defer p.CloseAll()
	in := codexRouterInput()
	p.sessions[in.SessionKey] = &sessionEntry{agentName: in.AgentName, sessionKey: in.SessionKey, protocol: ProtocolCodexSDK, session: &idleReleaseTestSession{}}
	if _, err := p.GetOrCreate(t.Context(), in); err == nil {
		t.Fatal("reused interactive session with router tools")
	}
}

func TestCodexRouterCancellationStopsProvider(t *testing.T) {
	path, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex app-server not installed")
	}
	start, stopped := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(start)
		select {
		case <-r.Context().Done():
			close(stopped)
		case <-ctx.Done():
		}
	}))
	defer mock.Close()
	defer cancel()
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(fmt.Sprintf("model_provider='llmux'\n[model_providers.llmux]\nwire_api='responses'\nenv_key='LLMUX_API_KEY'\nbase_url='%s/v1'\n", mock.URL)), 0600); err != nil {
		t.Fatal(err)
	}
	sess, err := openCodexRouter(Definition{Command: path, Env: map[string]string{"LLMUX_API_KEY": "fixture"}}, codexRouterInput())
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	result := make(chan error, 1)
	go func() { result <- sess.SendMessage(ctx, "test brief") }()
	select {
	case <-start:
	case err := <-result:
		t.Fatalf("early exit: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := sess.CancelCurrentTurn(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != context.Canceled {
			t.Errorf("exit: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("provider left running")
	}
}
