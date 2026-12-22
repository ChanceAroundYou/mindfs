package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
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

	input := mcpCall(1, "task_create", map[string]any{"input": "fix bug", "workflow": "wf_1:draft-r1"}) +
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
	if bodies[0]["input"] != "fix bug" || bodies[0]["workflow_choice"] != "specified" || bodies[0]["workflow_version_id"] != "wf_1:draft-r1" || bodies[0]["root_id"] != "proj" {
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

func TestMCPToolsetTaskWorkflowSelectionNormalized(t *testing.T) {
	var bodies []map[string]any
	h := func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		bodies = append(bodies, body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}
	client := newSessionTestClient(t, h, "")

	input := mcpCall(1, "task_message", map[string]any{"task_id": "task_1", "body": "go", "workflow": "wf_2:draft-r3"}) +
		mcpCall(2, "task_create", map[string]any{"input": "run", "workflow": "specified", "workflow_version_id": "wf_3:v7"}) +
		mcpCall(3, "task_create", map[string]any{"input": "run2", "workflow_version_id": "wf_4:draft-r1"})
	replies, err := runMCPToolset(t, client, input)
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if len(replies) != 3 || len(bodies) != 3 {
		t.Fatalf("replies=%v bodies=%v", replies, bodies)
	}
	for i, reply := range replies {
		result, _ := reply["result"].(map[string]any)
		if result["isError"] == true {
			t.Fatalf("reply %d isError: %v", i, reply)
		}
	}
	want := []map[string]any{
		{"workflow_choice": "specified", "workflow_version_id": "wf_2:draft-r3"},
		{"workflow_choice": "specified", "workflow_version_id": "wf_3:v7"},
		{"workflow_choice": "specified", "workflow_version_id": "wf_4:draft-r1"},
	}
	for i, w := range want {
		for k, v := range w {
			if bodies[i][k] != v {
				t.Fatalf("call %d body[%s]=%v want %v (full %v)", i, k, bodies[i][k], v, bodies[i])
			}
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
		"POST /local/api/agent/tasks/task_1/messages?",
		"POST /local/api/agent/tasks/task_1/cancel?reason=stop",
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("call %d = %q, want %q", i, calls[i], want[i])
		}
	}
}

func TestMCPToolsetTaskCancelReasonOptional(t *testing.T) {
	var calls []string
	h := func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}
	client := newSessionTestClient(t, h, "")

	// worker 彻底免审批后，cancel 的 reason 只是可选审计上下文，MCP 工具层不再强制必填。
	input := mcpCall(1, "task_cancel", map[string]any{"task_id": "task_1"})
	replies, err := runMCPToolset(t, client, input)
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if len(calls) != 1 {
		t.Fatalf("cancel without reason did not reach server, calls=%v replies=%v", calls, replies)
	}
	if want := "POST /local/api/agent/tasks/task_1/cancel?"; calls[0] != want {
		t.Fatalf("call = %q, want %q（reason 应可省略）", calls[0], want)
	}
}

// 描述跟随最终生命周期语义：任务只有 pending/running/success/cancelled，
// 没有 paused；cancel 是唯一收成终态的取消，Router 只能建议、用户经 UI/CLI 取消。
// task_get 的返回值不再含已删除的「阶段」概念。
func TestMCPToolDescriptionsFollowLifecycleSemantics(t *testing.T) {
	tools := newMCPToolset(nil, "", "").tools()
	byName := map[string]string{}
	for _, tool := range tools {
		byName[tool.Name] = tool.Description
	}
	cancel := byName["task_cancel"]
	for _, want := range []string{"终态 cancelled", "用户在 UI/CLI 执行", "Router 不能自行取消"} {
		if !strings.Contains(cancel, want) {
			t.Fatalf("task_cancel 描述缺少 %q: %s", want, cancel)
		}
	}
	for _, gone := range []string{"pause", "resume", "terminate"} {
		if strings.Contains(cancel, gone) {
			t.Fatalf("task_cancel 描述仍引用已删除的 %q: %s", gone, cancel)
		}
	}
	get := byName["task_get"]
	if !strings.Contains(get, "最近活动") || strings.Contains(get, "阶段") {
		t.Fatalf("task_get 描述未跟随对话模型语义: %s", get)
	}
}

func TestMCPTaskListStatusDescriptionMatchesFourStatuses(t *testing.T) {
	var desc string
	for _, tool := range newMCPToolset(nil, "", "").tools() {
		if tool.Name != "task_list" {
			continue
		}
		props, _ := tool.InputSchema["properties"].(map[string]any)
		status, _ := props["status"].(map[string]any)
		desc, _ = status["description"].(string)
	}
	if !strings.Contains(desc, "pending / running / success / cancelled") {
		t.Fatalf("task_list status 描述未列出四个任务状态: %q", desc)
	}
	for _, stale := range []string{"done", "blocked", "paused"} {
		if strings.Contains(desc, stale) {
			t.Fatalf("task_list status 描述仍含退役状态 %q: %q", stale, desc)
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
	var gotPath, gotNode string
	var gotBody map[string]any
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		gotPath, gotNode = r.URL.Path, r.URL.Query().Get("node")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"harness":"mindfs","requested_model":"haiku","selected_model":"haiku","reported_model":"haiku","child_session_id":"sess-1","reply_text":"pong","status":"ok","exit_code":0}`))
	}, "")
	replies, err := runMCPToolset(t, client, mcpCall(1, "dispatch", map[string]any{
		"harness": "mindfs", "model": "haiku", "prompt": "ping",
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
	if receipt["status"] != "ok" || receipt["reply_text"] != "pong" {
		t.Fatalf("receipt = %v", receipt)
	}
	if gotPath != "/local/api/agent/dispatch" || gotNode != "local" {
		t.Fatalf("daemon call = %q node=%q", gotPath, gotNode)
	}
	if gotBody["harness"] != "mindfs" || gotBody["model"] != "haiku" || gotBody["prompt"] != "ping" {
		t.Fatalf("request body = %v", gotBody)
	}
	if wd, _ := gotBody["work_dir"].(string); strings.TrimSpace(wd) == "" {
		t.Fatalf("local dispatch must carry the CLI working directory: %v", gotBody)
	}
}

// The daemon owns harness execution and the receipt: its verdict is returned
// verbatim, including a fail-closed unknown harness.
func TestMCPToolsetDispatchPassesTargetVerdict(t *testing.T) {
	var called bool
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"harness":"nope","status":"unknown_harness","exit_code":3,"error":"unknown harness"}`))
	}, "")
	replies, err := runMCPToolset(t, client, mcpCall(1, "dispatch", map[string]any{
		"harness": "nope", "model": "x", "prompt": "ping",
	}))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if !called {
		t.Fatal("dispatch must go through the daemon gateway")
	}
	result, text := mcpTextContent(t, replies[0])
	if result["isError"] == true {
		t.Fatalf("target verdict must be data: %s", text)
	}
	if !strings.Contains(text, "unknown_harness") {
		t.Fatalf("verdict lost: %s", text)
	}
}

func TestMCPToolsetDispatchRemoteNodeUsesQuery(t *testing.T) {
	var gotNode string
	var gotBody map[string]any
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		gotNode = r.URL.Query().Get("node")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","exit_code":0}`))
	}, "")
	if _, err := runMCPToolset(t, client, mcpCall(1, "dispatch", map[string]any{
		"harness": "claude", "model": "haiku", "prompt": "ping", "node": "fn",
	})); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if gotNode != "fn" {
		t.Fatalf("node query = %q", gotNode)
	}
	if _, ok := gotBody["work_dir"]; ok {
		t.Fatalf("cross-node dispatch must not send the origin working directory: %v", gotBody)
	}
}

func TestMCPToolsetDispatchRequiresPrompt(t *testing.T) {
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("dispatch without prompt must not reach the daemon: %s", r.URL.Path)
	}, "")
	replies, err := runMCPToolset(t, client, mcpCall(1, "dispatch", map[string]any{"harness": "mindfs", "model": "haiku"}))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	result, _ := mcpTextContent(t, replies[0])
	if result["isError"] != true {
		t.Fatalf("missing prompt must be isError: %v", replies[0])
	}
}

func TestMCPToolsetSessionScheduleNodeRootTools(t *testing.T) {
	var calls []string
	var bodies []map[string]any
	h := func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		bodies = append(bodies, body)
		calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}
	client := newSessionTestClient(t, h, "")

	input := mcpCall(1, "session_list", map[string]any{"node": "pc-wsl"}) +
		mcpCall(2, "session_get", map[string]any{"session_id": "s1"}) +
		mcpCall(3, "session_send", map[string]any{"session_id": "s1", "message": "hi"}) +
		mcpCall(4, "schedule_list", map[string]any{}) +
		mcpCall(5, "schedule_run", map[string]any{"schedule_id": "sch1"}) +
		mcpCall(6, "node_list", map[string]any{}) +
		mcpCall(7, "root_list", map[string]any{})
	replies, err := runMCPToolset(t, client, input)
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if len(replies) != 7 {
		t.Fatalf("replies = %d, want 7: %v", len(replies), replies)
	}
	want := []string{
		"GET /local/api/agent/sessions?node=pc-wsl&root=proj",
		"GET /local/api/agent/sessions/s1?root=proj",
		"POST /local/api/agent/sessions/s1/messages?root=proj",
		"GET /local/api/agent/schedules?root=proj",
		"POST /local/api/agent/schedules/sch1/run?root=proj",
		"GET /local/api/agent/nodes?",
		"GET /local/api/agent/roots?",
	}
	for i, w := range want {
		if calls[i] != w {
			t.Fatalf("call %d = %q, want %q", i, calls[i], w)
		}
	}
	if bodies[2]["message"] != "hi" || bodies[2]["root_id"] != "proj" {
		t.Fatalf("session_send body = %v", bodies[2])
	}
	sender, _ := bodies[2]["sender"].(map[string]any)
	if sender == nil || sender["reply_mode"] != "async" {
		t.Fatalf("session_send sender = %v", bodies[2]["sender"])
	}
}
