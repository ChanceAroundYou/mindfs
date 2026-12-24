package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestLCCapabilityUse locks the CLI/MCP half of 4d: shared wait/timeout
// parameters, send-and-continue async semantics, wait_unavailable on the
// task/owner channel, and fail-closed no_valid_mandate errors.
func TestLCCapabilityUse(t *testing.T) {
	t.Run("cli async send returns and lets the caller continue", func(t *testing.T) {
		var calls []string
		var body map[string]any
		h := func(w http.ResponseWriter, r *http.Request) {
			calls = append(calls, r.Method+" "+r.URL.Path)
			if r.Body != nil {
				raw, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(raw, &body)
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"request_id":"req-1","turn_seq":2,"queued":true}`))
		}
		code, stdout, stderr := runSessionCLI(t, h, "send", "task_1", "hi", "--root", "mindfs")
		if code != exitOK {
			t.Fatalf("exit=%d want 0, stderr=%q", code, stderr)
		}
		if len(calls) != 1 || !strings.Contains(stdout, "req-1") {
			t.Fatalf("async send must return once: calls=%v stdout=%q", calls, stdout)
		}
		sender, _ := body["sender"].(map[string]any)
		if sender == nil || sender["reply_mode"] != "async" {
			t.Fatalf("sender = %v, want reply_mode=async", body["sender"])
		}
	})

	t.Run("mcp async send returns and lets the caller continue", func(t *testing.T) {
		var calls []string
		var body map[string]any
		client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"request_id":"req-2","turn_seq":1,"queued":true}`))
		}, "")
		replies, err := runMCPToolset(t, client, mcpCall(1, "session_send", map[string]any{
			"session_id": "s1", "message": "hi", "root_id": "other-root",
		}))
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
		result, text := mcpTextContent(t, replies[0])
		if result["isError"] == true || !strings.Contains(text, "req-2") {
			t.Fatalf("async send must return immediately without error: %v", replies[0])
		}
		if len(calls) != 1 || calls[0] != "POST /local/api/agent/sessions/s1/messages?root=other-root" {
			t.Fatalf("calls = %v", calls)
		}
		sender, _ := body["sender"].(map[string]any)
		if sender == nil || sender["reply_mode"] != "async" || body["root_id"] != "other-root" {
			t.Fatalf("body = %v, want async sender and root_id override", body)
		}
	})

	t.Run("cli wait on task owner channel reports wait unavailable", func(t *testing.T) {
		h := func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/wait") {
				t.Error("wait endpoint must not be polled when wait capability is unavailable")
			}
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"target session is bound to a kanban task; use mindfs task message instead","code":"target_is_task_session","task_id":"task_1","hint":"mindfs task message"}`))
		}
		code, _, stderr := runSessionCLI(t, h, "send", "task_1", "hi", "--root", "mindfs", "--wait")
		if code != exitDenied {
			t.Fatalf("exit=%d want %d, stderr=%q", code, exitDenied, stderr)
		}
		if !strings.Contains(stderr, "wait_unavailable") || !strings.Contains(stderr, "mindfs task message") {
			t.Fatalf("stderr must expose wait_unavailable and the real entry: %q", stderr)
		}
	})

	t.Run("cli invalid mandate fails closed", func(t *testing.T) {
		h := func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"delegation revoked","code":"no_valid_mandate","message":"delegation revoked"}`))
		}
		code, _, stderr := runSessionCLI(t, h, "send", "task_1", "hi", "--root", "mindfs")
		if code != exitDenied {
			t.Fatalf("exit=%d want %d, stderr=%q", code, exitDenied, stderr)
		}
		if !strings.Contains(stderr, "no_valid_mandate") || !strings.Contains(stderr, "do not guess") {
			t.Fatalf("stderr must keep no_valid_mandate semantics: %q", stderr)
		}
	})

	t.Run("mcp schemas share wait and timeout parameters", func(t *testing.T) {
		tools := newMCPToolset(nil, "", "").tools()
		props := func(name string) map[string]any {
			for _, tool := range tools {
				if tool.Name == name {
					p, _ := tool.InputSchema["properties"].(map[string]any)
					return p
				}
			}
			t.Fatalf("missing MCP tool %q", name)
			return nil
		}
		for _, key := range []string{"root_id", "wait", "timeout"} {
			if _, ok := props("session_send")[key]; !ok {
				t.Fatalf("session_send schema missing %q: %v", key, props("session_send"))
			}
		}
		for _, key := range []string{"wait", "timeout"} {
			if _, ok := props("task_message")[key]; !ok {
				t.Fatalf("task_message schema missing %q: %v", key, props("task_message"))
			}
		}
	})

	t.Run("mcp task_message rejects wait with the shared error", func(t *testing.T) {
		client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("wait request must be rejected before calling gateway: %s", r.URL.Path)
		}, "")
		replies, err := runMCPToolset(t, client, mcpCall(1, "task_message", map[string]any{
			"task_id": "task_1", "body": "report", "wait": true,
		}))
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
		result, text := mcpTextContent(t, replies[0])
		if result["isError"] != true {
			t.Fatalf("wait on task_message must be isError: %v", replies[0])
		}
		if !strings.Contains(text, "wait_unavailable") || !strings.Contains(text, "mindfs task message") {
			t.Fatalf("error text must expose wait_unavailable and the real entry: %q", text)
		}
	})

	t.Run("mcp session_send wait on task target reports wait unavailable", func(t *testing.T) {
		var body map[string]any
		client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"target session is bound to a kanban task; use mindfs task message instead","code":"target_is_task_session","task_id":"task_1","hint":"mindfs task message"}`))
		}, "")
		replies, err := runMCPToolset(t, client, mcpCall(1, "session_send", map[string]any{
			"session_id": "router-task_1", "message": "hi", "wait": true,
		}))
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
		result, text := mcpTextContent(t, replies[0])
		if result["isError"] != true {
			t.Fatalf("wait on task session must be isError: %v", replies[0])
		}
		if !strings.Contains(text, "wait_unavailable") || !strings.Contains(text, "mindfs task message") {
			t.Fatalf("error text must expose wait_unavailable and the real entry: %q", text)
		}
		sender, _ := body["sender"].(map[string]any)
		if sender == nil || sender["reply_mode"] != "wait" {
			t.Fatalf("sender = %v, want wire reply_mode=wait before rejection", body["sender"])
		}
	})

	t.Run("mcp invalid mandate keeps code and guidance", func(t *testing.T) {
		client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"delegation revoked","code":"no_valid_mandate","message":"delegation revoked"}`))
		}, "")
		replies, err := runMCPToolset(t, client, mcpCall(1, "task_message", map[string]any{
			"task_id": "task_1", "body": "status?",
		}))
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
		result, text := mcpTextContent(t, replies[0])
		if result["isError"] != true {
			t.Fatalf("invalid mandate must be isError: %v", replies[0])
		}
		if !strings.Contains(text, "no_valid_mandate") || !strings.Contains(text, "do not guess") {
			t.Fatalf("error text must keep no_valid_mandate semantics: %q", text)
		}
	})
}
