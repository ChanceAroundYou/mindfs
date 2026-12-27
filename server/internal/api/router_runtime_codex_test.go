package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/kanban"
)

func TestTaskCodexRouterAcrossTurns(t *testing.T) {
	path, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex not installed")
	}
	app, root, _ := newWindowTestApp(t)
	app.AccountDir = t.TempDir()
	app.Agents = agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Command: path, Protocol: agent.ProtocolCodexSDK, Env: map[string]string{"LLMUX_API_KEY": "fixture"}}}})
	defer app.Agents.CloseAll()
	var count atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req struct {
			Tools []struct{ Name string }
			Model string
		}
		i := count.Add(1)
		if json.Unmarshal(b, &req) != nil || req.Model != "gpt-6.3-astra" || len(req.Tools) != len(kanban.RouterToolSurface()) || !strings.Contains(string(b), "router_start_runflow") || strings.Contains(string(b), "session was migrated") {
			t.Error("router brief, model or registry mismatch")
			w.WriteHeader(400)
			return
		}
		item := `{"type":"function_call","name":"router_message_user","id":"fc_1","arguments":"{\"body\":\"test\",\"purpose\":\"chat\"}","call_id":"call_a"}`
		if i%2 == 0 {
			if !strings.Contains(string(b), fmt.Sprintf("recorded-%d", i/2)) {
				t.Error("wrong collector result")
			}
			item = `{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"done"}]}`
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
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	for turn := 1; turn <= 2; turn++ {
		req := kanban.RouterAgentRequest{RootID: root, TaskID: "one", Agent: "codex", Model: "gpt-6.3-astra", Effort: "low", Prompt: "brief", DeveloperInstructions: kanban.RouterDeveloperInstructions(), Tools: kanban.RouterToolSurface(), ToolPolicy: kanban.DefaultRouterToolPolicy()}
		for k := range req.Tools {
			if req.Tools[k].Name == "router_message_user" {
				req.Tools[k].Handler = func(context.Context, json.RawMessage) (string, error) { return fmt.Sprintf("recorded-%d", turn), nil }
			}
		}
		got, err := app.RunRouterTurn(ctx, req)
		if err != nil || got.FinalText != "done" || got.Meta.PromptTokens != 40 {
			t.Fatalf("turn %d: %+v err=%v", turn, got, err)
		}
		if _, ok := app.Agents.Get("codex-router-one"); ok {
			t.Error("turn runtime retained")
		}
	}
	if count.Load() != 4 {
		t.Errorf("got %d provider requests", count.Load())
	}
}

func TestCodexTaskRouterTurnInvalidatesHandles(t *testing.T) {
	app := &AppContext{}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	calls := 0
	specs := []kanban.RouterToolSpec{{Name: "router_test", Handler: func(context.Context, json.RawMessage) (string, error) { calls++; return "done", nil }}}
	app.routerToolBindings("root", "task").Set(specs)
	legacy := app.routerToolHandles("root", "task")
	app.dropRouterToolBindings("root", "router-task")
	first, release := app.bindCodexTaskTools(ctx, "root", "router-task", specs)
	if _, err := legacy[0].Handler(t.Context(), nil); err == nil {
		t.Error("old Claude callback reached Codex turn")
	}
	second, end := app.bindCodexTaskTools(ctx, "root", "router-task", specs)
	defer end()
	release()
	if _, err := first[0].Handler(t.Context(), nil); err == nil {
		t.Error("stale call")
	}
	if _, err := second[0].Handler(t.Context(), nil); err != nil {
		t.Error(err)
	}
	stop()
	if _, err := second[0].Handler(t.Context(), nil); err == nil {
		t.Error("cancelled call")
	}
	if calls != 1 {
		t.Errorf("handler calls = %d", calls)
	}
}

// Explicit opt-in: this uses the configured model provider. No real task, run,
// workspace or message is exposed; every tool is replaced by a fixture handler.
func TestTaskCodexRouterProviderSmoke(t *testing.T) {
	if os.Getenv("MINDFS_TEST_CODEX_ROUTER_PROVIDER") != "1" {
		t.Skip("requires explicit provider opt-in")
	}
	app, root, _ := newWindowTestApp(t)
	app.AccountDir = t.TempDir()
	app.Agents = agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Command: "codex", Protocol: agent.ProtocolCodexSDK}}})
	defer app.Agents.CloseAll()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	for _, tc := range []struct{ name, args string }{
		{"router_inspect_task", "{}"},
		{"router_start_runflow", `{"body":"check fixture"}`},
		{"router_read_file", `{"path":"fixture.txt"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := kanban.RouterAgentRequest{
				RootID: root, TaskID: "synthetic", Agent: "codex", Model: "gpt-6.3-astra", Effort: "low",
				Prompt:                fmt.Sprintf("Call %s exactly once with arguments %s. Reply with the exact value of fixture_result only.", tc.name, tc.args),
				DeveloperInstructions: "This is an isolated tool round trip. All tools are simulated. No active execution exists. Use only the requested tool and return its fixture_result in your final text.",
				Tools:                 kanban.RouterToolSurface(), ToolPolicy: kanban.DefaultRouterToolPolicy(),
			}
			calls := 0
			receipt := "mindfs-" + rand.Text()
			var argsOK bool
			for i := range req.Tools {
				name := req.Tools[i].Name
				req.Tools[i].Handler = func(_ context.Context, args json.RawMessage) (string, error) {
					calls++
					argsOK = name == tc.name && fixtureArgsMatch(name, args, tc.args)
					if !argsOK {
						return "", fmt.Errorf("unexpected tool or arguments for %q", name)
					}
					return fmt.Sprintf(`{"fixture_result":%q}`, receipt), nil
				}
				if name == tc.name && name == "router_read_file" {
					req.Tools = req.Tools[i : i+1]
					req.SessionKey = "verify-synthetic"
					req.ReadOnly = true
					break
				}
			}
			got, err := app.RunRouterTurn(ctx, req)
			match := strings.TrimSpace(got.FinalText) == receipt
			if err != nil || !argsOK || !match || calls != 1 {
				t.Fatalf("calls=%d args=%t result matches=%t response=%.140q err=%v", calls, argsOK, match, got.FinalText, err)
			}
			t.Logf("Astra returned exact tool receipt. In=%d out=%d", got.Meta.PromptTokens, got.Meta.CompletionTokens)
		})
	}
}

// Codex may supply the schema's default byte range explicitly.
func fixtureArgsMatch(name string, args json.RawMessage, want string) bool {
	var got, expected map[string]any
	if json.Unmarshal(args, &got) != nil || got == nil || json.Unmarshal([]byte(want), &expected) != nil {
		return false
	}
	if name == "router_read_file" {
		if got["max_bytes"] == float64(8192) {
			delete(got, "max_bytes")
		}
		if got["offset"] == float64(0) {
			delete(got, "offset")
		}
	}
	return reflect.DeepEqual(got, expected)
}

func TestRouterFixtureReadArguments(t *testing.T) {
	const expected = `{"path":"fixture.txt"}`
	for _, raw := range []string{expected, `{"max_bytes":8192,"offset":0,"path":"fixture.txt"}`} {
		if !fixtureArgsMatch("router_read_file", json.RawMessage(raw), expected) {
			t.Error(raw)
		}
	}
	for _, raw := range []string{`{"path":"other"}`, `{"path":"fixture.txt","offset":1}`, `{"path":"fixture.txt","write":true}`} {
		if fixtureArgsMatch("router_read_file", json.RawMessage(raw), expected) {
			t.Error(raw)
		}
	}
}

func TestCodexTaskRouterVerifierScope(t *testing.T) {
	app := &AppContext{Agents: agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK}}})}
	defer app.Agents.CloseAll()
	var read kanban.RouterToolSpec
	for _, tool := range kanban.RouterToolSurface() {
		if tool.Name == "router_read_file" {
			read = tool
		}
	}
	req := kanban.RouterAgentRequest{ReadOnly: true, Tools: []kanban.RouterToolSpec{read}}
	if err := app.checkCodexTaskRouter(req); err != nil {
		t.Fatal(err)
	}
	req.Cwd = t.TempDir()
	if err := app.checkCodexTaskRouter(req); err == nil {
		t.Error("workspace exposed as cwd")
	}
	req.Cwd = ""
	delivery := read
	delivery.Name = "router_read_nonfile_delivery"
	delivery.Action = "read_nonfile_delivery"
	req.Tools = []kanban.RouterToolSpec{read, delivery}
	if err := app.checkCodexTaskRouter(req); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"duplicate", "handler", "class", "mutable", "object", "unknown", "action"} {
		other := delivery
		switch bad {
		case "duplicate":
			other = read
		case "handler":
			other.Handler = nil
		case "class":
			other.Class = kanban.RouterToolWrite
		case "mutable":
			other.Mutability = kanban.RouterToolMutable
		case "object":
			other.Object = kanban.RouterToolNode
		case "unknown":
			other.Name = "router_read_unknown"
		case "action":
			other.Action = "write"
		}
		req.Tools = []kanban.RouterToolSpec{read, other}
		if err := app.checkCodexTaskRouter(req); err == nil {
			t.Errorf("allowed invalid reader: %s", bad)
		}
	}
	req.Tools = kanban.RouterToolSurface()
	if err := app.checkCodexTaskRouter(req); err == nil {
		t.Error("verifier given mutable registry")
	}
}
