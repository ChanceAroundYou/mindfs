package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/internal/mcpserver"
)

func runMCPToolset(t *testing.T, client *agentCLIClient, input string) ([]map[string]any, error) {
	t.Helper()
	srv := &mcpserver.Server{Name: "mindfs", Version: "test", Tools: newMCPToolset(client, "proj", "").tools()}
	var out strings.Builder
	err := srv.Serve(context.Background(), strings.NewReader(input), &out)
	var replies []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var msg map[string]any
		if jerr := json.Unmarshal([]byte(line), &msg); jerr != nil {
			t.Fatalf("reply not JSON: %q: %v", line, jerr)
		}
		replies = append(replies, msg)
	}
	return replies, err
}

func mcpCall(id int, tool string, args map[string]any) string {
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args},
	})
	return string(payload) + "\n"
}

func TestMCPToolsetTaskCreateAndList(t *testing.T) {
	var calls []string
	var bodies []map[string]any
	h := func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		bodies = append(bodies, body)
		calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"task":{"id":"task_1","status":"pending"},"tasks":[{"id":"task_1"}]}`))
	}
	client := newSessionTestClient(t, h, "")

	input := mcpCall(1, "task_create", map[string]any{"input": "fix bug", "workflow": "wf_1"}) +
		mcpCall(2, "task_list", map[string]any{"status": "pending", "limit": 5})
	replies, err := runMCPToolset(t, client, input)
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if len(replies) != 2 {
		t.Fatalf("replies = %v", replies)
	}
	if calls[0] != "POST /local/api/agent/tasks?root=proj" {
		t.Fatalf("task_create call = %q", calls[0])
	}
	if bodies[0]["input"] != "fix bug" || bodies[0]["workflow_choice"] != "wf_1" || bodies[0]["root_id"] != "proj" {
		t.Fatalf("task_create body = %v", bodies[0])
	}
	if calls[1] != "GET /local/api/agent/tasks?limit=5&root=proj&status=pending" {
		t.Fatalf("task_list call = %q", calls[1])
	}
	for i, reply := range replies {
		result, _ := reply["result"].(map[string]any)
		if result["isError"] == true {
			t.Fatalf("reply %d isError: %v", i, reply)
		}
	}
}

func TestMCPToolsetTaskGetMessageCancel(t *testing.T) {
	var calls []string
	h := func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}
	client := newSessionTestClient(t, h, "")

	input := mcpCall(1, "task_get", map[string]any{"task_id": "task_1"}) +
		mcpCall(2, "task_message", map[string]any{"task_id": "task_1", "body": "continue"}) +
		mcpCall(3, "task_cancel", map[string]any{"task_id": "task_1", "reason": "stop"})
	replies, err := runMCPToolset(t, client, input)
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if len(replies) != 3 {
		t.Fatalf("replies = %v", replies)
	}
	want := []string{
		"GET /local/api/agent/tasks/task_1?root=proj",
		"POST /local/api/agent/tasks/task_1/activities?",
		"POST /local/api/agent/tasks/task_1/cancel?reason=stop",
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("call %d = %q, want %q", i, calls[i], want[i])
		}
	}
}

func TestMCPToolsetWorkflowTools(t *testing.T) {
	var calls []string
	h := func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"workflows":[],"workflow":{"id":"wf_1"}}`))
	}
	client := newSessionTestClient(t, h, "")

	input := mcpCall(1, "workflow_list", nil) +
		mcpCall(2, "workflow_get", map[string]any{"workflow_id": "wf_1"}) +
		mcpCall(3, "workflow_available", map[string]any{"input": "translate"})
	replies, err := runMCPToolset(t, client, input)
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if len(replies) != 3 {
		t.Fatalf("replies = %v", replies)
	}
	want := []string{
		"GET /local/api/agent/workflows?",
		"GET /local/api/agent/workflows/wf_1?root=proj",
		"GET /local/api/agent/workflows/available?root=proj&user_input=translate",
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("call %d = %q, want %q", i, calls[i], want[i])
		}
	}
}

func TestMCPToolsetGovernanceErrorSurfaces(t *testing.T) {
	h := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"action_status":"pending_approval","approval_id":"appr_1","exit_code":12,"message":"created L3 approval"}`))
	}
	client := newSessionTestClient(t, h, "")

	replies, err := runMCPToolset(t, client, mcpCall(1, "task_cancel", map[string]any{"task_id": "task_1", "reason": "stop"}))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	result, _ := replies[0]["result"].(map[string]any)
	if result["isError"] != true {
		t.Fatalf("governance outcome must be isError: %v", replies[0])
	}
	content, _ := result["content"].([]any)
	block, _ := content[0].(map[string]any)
	text, _ := block["text"].(string)
	if !strings.Contains(text, "pending_approval") || !strings.Contains(text, "appr_1") {
		t.Fatalf("text = %q", text)
	}
}

func TestMCPToolsetRequiresArguments(t *testing.T) {
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {}, "")
	replies, err := runMCPToolset(t, client, mcpCall(1, "task_create", map[string]any{}))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	result, _ := replies[0]["result"].(map[string]any)
	if result["isError"] != true {
		t.Fatalf("missing input must be isError: %v", replies[0])
	}
}

func newMCPDispatchFixture(t *testing.T) *httptest.Server {
	t.Helper()
	rootPath := t.TempDir()
	rootJSON, _ := json.Marshal(rootPath)
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"version":"v-fake"}`))
	})
	mux.HandleFunc("/api/agents", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"agents":[{"name":"claude","installed":true,"available":true,"models":[{"id":"haiku"}]}]}`))
	})
	mux.HandleFunc("/api/dirs", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"id":"proj","root_path":` + string(rootJSON) + `}]`))
	})
	mux.HandleFunc("/api/sessions", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"session_key":"sess-1","agent":"claude","model":"haiku"}`))
	})
	mux.HandleFunc("/api/sessions/sess-1/messages", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"session_key":"sess-1","request_id":"req-1"}`))
	})
	mux.HandleFunc("/api/sessions/sess-1/turns/req-1/wait", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"completed","reply_text":"pong"}`))
	})
	mux.HandleFunc("/api/sessions/sess-1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"model":"haiku"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func mcpTextContent(t *testing.T, reply map[string]any) (map[string]any, string) {
	t.Helper()
	result, _ := reply["result"].(map[string]any)
	if result == nil {
		t.Fatalf("no result: %v", reply)
	}
	content, _ := result["content"].([]any)
	block, _ := content[0].(map[string]any)
	text, _ := block["text"].(string)
	return result, text
}

func TestMCPToolsetDispatchReturnsReceipt(t *testing.T) {
	srv := newMCPDispatchFixture(t)
	t.Setenv("MINDFS_DISPATCH_BASE_URL", srv.URL)
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("dispatch must not go through the gateway client: %s %s", r.Method, r.URL.Path)
	}, "")

	replies, err := runMCPToolset(t, client, mcpCall(1, "dispatch", map[string]any{
		"harness": "mindfs", "model": "haiku", "prompt": "ping",
	}))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	result, text := mcpTextContent(t, replies[0])
	if result["isError"] == true {
		t.Fatalf("dispatch isError: %s", text)
	}
	var receipt map[string]any
	if err := json.Unmarshal([]byte(text), &receipt); err != nil {
		t.Fatalf("receipt is not JSON: %q: %v", text, err)
	}
	if receipt["status"] != "ok" || receipt["exit_code"] != float64(0) {
		t.Fatalf("receipt = %v", receipt)
	}
	if receipt["requested_model"] != "haiku" || receipt["selected_model"] != "haiku" || receipt["reported_model"] != "haiku" {
		t.Fatalf("receipt models = %v", receipt)
	}
	if receipt["child_session_id"] != "sess-1" || receipt["reply_text"] != "pong" {
		t.Fatalf("receipt = %v", receipt)
	}
}

func TestMCPToolsetDispatchUnknownHarnessFailsClosed(t *testing.T) {
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("unknown harness must not reach the gateway: %s", r.URL.Path)
	}, "")

	replies, err := runMCPToolset(t, client, mcpCall(1, "dispatch", map[string]any{
		"harness": "definitely-not-a-harness", "model": "x", "prompt": "hello",
	}))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	result, text := mcpTextContent(t, replies[0])
	if result["isError"] == true {
		t.Fatalf("a receipt is returned even on failure: %s", text)
	}
	var receipt map[string]any
	if err := json.Unmarshal([]byte(text), &receipt); err != nil {
		t.Fatalf("receipt is not JSON: %q: %v", text, err)
	}
	if receipt["status"] != "unknown_harness" || receipt["exit_code"] != float64(3) {
		t.Fatalf("receipt = %v", receipt)
	}
}

func TestMCPToolsetDispatchRequiresPrompt(t *testing.T) {
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {}, "")
	replies, err := runMCPToolset(t, client, mcpCall(1, "dispatch", map[string]any{
		"harness": "claude", "model": "haiku",
	}))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	result, _ := mcpTextContent(t, replies[0])
	if result["isError"] != true {
		t.Fatalf("missing prompt must be isError: %v", replies[0])
	}
}

func writeMCPClaudeStub(t *testing.T, initModel, assistantModel string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "claude")
	script := `#!/bin/sh
set -eu
if [ "$1" = "--version" ]; then echo "2.1.283 (Claude Code)"; exit 0; fi
if [ "$1" = "--help" ]; then echo "--model <model>"; echo "-p, --print"; exit 0; fi
cat >/dev/null
echo '{"type":"system","subtype":"init","session_id":"sess-mcp","model":"` + initModel + `"}'
echo '{"type":"assistant","message":{"model":"` + assistantModel + `"}}'
echo '{"type":"result","result":"pong"}'
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	return path
}

func mcpDispatchReceipt(t *testing.T, initModel, assistantModel string) map[string]any {
	t.Helper()
	t.Setenv("MINDFS_DISPATCH_CLAUDE_BIN", writeMCPClaudeStub(t, initModel, assistantModel))
	t.Setenv("ANTHROPIC_API_KEY", "test-token")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("dispatch must not go through the gateway client: %s", r.URL.Path)
	}, "")
	replies, err := runMCPToolset(t, client, mcpCall(1, "dispatch", map[string]any{
		"harness": "claude", "model": "haiku", "prompt": "ping",
	}))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	result, text := mcpTextContent(t, replies[0])
	if result["isError"] == true {
		t.Fatalf("receipt must be returned as data, not isError: %s", text)
	}
	var receipt map[string]any
	if err := json.Unmarshal([]byte(text), &receipt); err != nil {
		t.Fatalf("receipt is not JSON: %q: %v", text, err)
	}
	return receipt
}

func TestMCPToolsetDispatchSelectorIgnoredReturnsExitSix(t *testing.T) {
	receipt := mcpDispatchReceipt(t, "other-model", "other-model")
	if receipt["exit_code"] != float64(6) || receipt["status"] != "model_mismatch" {
		t.Fatalf("receipt = %v", receipt)
	}
	if receipt["selected_model"] != "other-model" || receipt["gateway_alias"] == true {
		t.Fatalf("receipt = %v", receipt)
	}
	if _, ok := receipt["stderr"]; !ok {
		t.Fatalf("failure receipt must carry stderr: %v", receipt)
	}
}

func TestMCPToolsetDispatchGatewayAliasSucceeds(t *testing.T) {
	receipt := mcpDispatchReceipt(t, "haiku", "Qwen4-35B-A3B")
	if receipt["exit_code"] != float64(0) || receipt["status"] != "ok" {
		t.Fatalf("receipt = %v", receipt)
	}
	if receipt["selected_model"] != "haiku" || receipt["reported_model"] != "Qwen4-35B-A3B" || receipt["gateway_alias"] != true {
		t.Fatalf("receipt = %v", receipt)
	}
}
