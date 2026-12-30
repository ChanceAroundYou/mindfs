package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestTaskCreateCLIAndMCPEmitSameRequestBody(t *testing.T) {
	var cliBody, mcpBody map[string]any
	requests := 0
	h := func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		requests++
		if requests == 1 {
			cliBody = body
		} else {
			mcpBody = body
		}
		_, _ = io.WriteString(w, `{"task":{"id":"t1"}}`)
	}
	cli := newSessionTestClient(t, h, "")
	cli.root = "proj"
	var out, stderr strings.Builder
	args := []string{"create", "fix bug", "--agent", "codex", "--model", "test-model", "--effort", "high", "--defer", "--worktree", "--workflow", "wf:v3"}
	if code := agentCLITask(args, cli, &out, &stderr); code != exitOK {
		t.Fatalf("CLI exit=%d stderr=%s", code, stderr.String())
	}
	mcp := newSessionTestClient(t, h, "")
	toolset := newMCPToolset(mcp, "proj", "")
	_, err := toolset.taskCreate(t.Context(), map[string]any{
		"input": "fix bug", "agent": "codex", "model": "test-model", "effort": "high", "defer": true,
		"worktree": true, "workflow": "wf:v3",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !sameJSONValue(cliBody, mcpBody) {
		t.Fatalf("CLI body=%v MCP body=%v", cliBody, mcpBody)
	}
}

func TestMCPTaskCreateRejectsUnknownAndWrongTypes(t *testing.T) {
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) { t.Error("invalid request reached gateway") }, "")
	toolset := newMCPToolset(client, "proj", "")
	cases := []map[string]any{
		{"input": "run", "mystery": true},
		{"input": "run", "defer": "yes"},
		{"input": "run", "worktree": "yes"},
		{"input": "run", "model": 42},
	}
	for _, args := range cases {
		if _, err := toolset.taskCreate(t.Context(), args); err == nil {
			t.Errorf("taskCreate(%v) accepted invalid argument", args)
		}
	}
}

func TestMCPTaskMessageRejectsUnknownAndWrongTypes(t *testing.T) {
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) { t.Error("invalid request reached gateway") }, "")
	toolset := newMCPToolset(client, "proj", "")
	for _, args := range []map[string]any{
		{"task_id": "t1", "body": "status", "wait": "false"},
		{"task_id": "t1", "body": "status", "timeout": 30},
		{"task_id": "t1", "body": "status", "defer": true},
	} {
		if _, err := toolset.taskMessage(t.Context(), args); err == nil {
			t.Errorf("taskMessage(%v) accepted invalid argument", args)
		}
	}
}

func TestTaskCreateRejectsWorkflowChoiceVersionConflict(t *testing.T) {
	if _, _, err := normalizeWorkflowSelection("wf:v2", "wf:v3"); err == nil {
		t.Fatal("conflicting pinned workflow versions must be rejected")
	}
}

func sameJSONValue(a, b any) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return string(left) == string(right)
}

func TestTaskCreatePreservesDispatchAndWakeDiagnostics(t *testing.T) {
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"task":{"id":"t1"},"dispatch_error":"worker offline","wake_diagnostic":{"processing":"unknown"},"wake_subscription":"waiting"}`)
	}, "")
	var out, stderr strings.Builder
	if code := agentCLITask([]string{"create", "fix"}, client, &out, &stderr); code != exitOK {
		t.Fatalf("exit=%d stderr=%s", code, stderr.String())
	}
	for _, want := range []string{"dispatch_error", "worker offline", "wake_diagnostic", "processing", "wake_subscription", "waiting"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q: %s", want, out.String())
		}
	}
}

func TestTaskCreateWorkflowVersionOnlyAndDeferReachGateway(t *testing.T) {
	var bodies []map[string]any
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		_, _ = io.WriteString(w, `{"task":{"id":"t1"}}`)
	}, "")
	var out, stderr strings.Builder
	args := []string{"create", "run", "--workflow-version-id", "wf:draft-r3", "--defer"}
	if code := agentCLITask(args, client, &out, &stderr); code != exitOK {
		t.Fatalf("CLI exit=%d stderr=%s", code, stderr.String())
	}
	if len(bodies) != 1 || bodies[0]["workflow_choice"] != "specified" || bodies[0]["workflow_version_id"] != "wf:draft-r3" || bodies[0]["start_immediately"] != false {
		t.Fatalf("CLI body=%v", bodies)
	}
	toolset := newMCPToolset(client, "", "")
	if _, err := toolset.taskCreate(t.Context(), map[string]any{
		"input": "run", "workflow_version_id": "wf:draft-r3", "defer": true,
	}); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 || !sameJSONValue(bodies[0], bodies[1]) {
		t.Fatalf("CLI body=%v MCP body=%v", bodies[0], bodies[1])
	}
}

func TestTaskHelpDescribesDispatchContractWithoutRouterAssumption(t *testing.T) {
	for _, stale := range []string{"默认由 Router", "未指定由 Router 选择", "不填由 Router 决定"} {
		if strings.Contains(agentCLITaskUsage, stale) {
			t.Errorf("task CLI help contains stale assumption %q", stale)
		}
	}
	for _, want := range []string{"单个 Worker", "project create-task", "高风险", "归档", "root_id", "回执", "原卡批准", "项目事件/报告", "wake_subscription"} {
		if !strings.Contains(agentCLITaskUsage, want) {
			t.Errorf("task CLI help missing %q", want)
		}
	}
}

func TestMCPAndCLIHelpDescriptionsDoNotRepeatStaleTaskClaims(t *testing.T) {
	forbidden := []string{
		"worker 直接放行", "worker 已免审批", "项目根路径", "项目根目录",
		"Router 不能自行取消", "触发下一轮 Router", "不填由 Router 决定",
	}
	var descriptions []string
	for _, tool := range newMCPToolset(nil, "", "").tools() {
		descriptions = append(descriptions, tool.Name+": "+tool.Description)
		props, _ := tool.InputSchema["properties"].(map[string]any)
		if tool.Name == "task_create" {
			for name, wantType := range map[string]string{"agent": "string", "model": "string", "effort": "string", "defer": "boolean", "workflow_version_id": "string"} {
				property, _ := props[name].(map[string]any)
				if property["type"] != wantType {
					t.Errorf("task_create.%s schema type=%v, want %s", name, property["type"], wantType)
				}
			}
		}
		for name, raw := range props {
			property, _ := raw.(map[string]any)
			if text, ok := property["description"].(string); ok {
				descriptions = append(descriptions, tool.Name+"."+name+": "+text)
			}
			if name == "root_id" && strings.Contains(fmt.Sprint(property["description"]), "根路径") {
				t.Errorf("%s root_id describes a file path rather than the project root: %v", tool.Name, property)
			}
		}
	}
	descriptions = append(descriptions, agentCLITaskUsage, agentCLIWorkflowUsage, agentCLIScheduleUsage)
	joined := strings.Join(descriptions, "\n")
	for _, stale := range forbidden {
		if strings.Contains(joined, stale) {
			t.Errorf("help/schema contains stale claim %q", stale)
		}
	}
	if !strings.Contains(joined, "wake_subscription") || !strings.Contains(joined, "wait_unavailable") || !strings.Contains(joined, "terminated/superseded") {
		t.Fatalf("help/schema omits response, wait, or owner disposition semantics")
	}
}
