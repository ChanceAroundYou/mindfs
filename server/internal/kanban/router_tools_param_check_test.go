package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// withTestEnums 把枚举源换成固定名单，钉住校验口径而不是本机配置。
func withTestEnums(t *testing.T) {
	t.Helper()
	original := nodeParamEnumsProvider
	nodeParamEnumsProvider = testParamEnums
	t.Cleanup(func() { nodeParamEnumsProvider = original })
}

func TestAuthoringValidationRejectsBadNodeParams(t *testing.T) {
	withTestEnums(t)
	d := WorkflowDefinition{Nodes: []WorkflowNode{
		agentNode("a1", map[string]any{"prompt": "x", "agent": "gpt"}),
		agentNode("a2", map[string]any{"prompt": "y", "agent": "claude", "model": "sonnet-9"}),
	}}
	err := ValidateWorkflowDefinitionForAuthoring(d)
	if err == nil {
		t.Fatal("authoring accepted bad agent/model")
	}
	for _, want := range []string{`agent="gpt"`, `model="sonnet-9"`, "allowed: claude, codex, auto"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error missing %q: %v", want, err)
		}
	}
}

// TestRouterToolsRejectBadNodeParams 钉住 Router 侧的报错口径：坏值在工具入参
// 这一步就拒，且错误里带着可选值，Router 一轮内自改而不是拖到执行期。
func TestRouterToolsRejectBadNodeParams(t *testing.T) {
	withTestEnums(t)
	store, _, run, _ := newWorkflowCommentFixture(t, "task-params", "run-params", twoAgentGraph())
	env := nodeAdminToolEnv(t, store, run.TaskID)
	bad := `{"workflow_id":"wf-1","graph":{"nodes":[{"id":"a1","kind":"agent","params":{"prompt":"x","agent":"gpt"}}]}}`
	if _, err := toolByName(t, env, "router_edit_workflow").Handler(context.Background(), json.RawMessage(bad)); err == nil {
		t.Fatal("router_edit_workflow accepted bad agent")
	} else if !strings.Contains(err.Error(), `agent="gpt"`) {
		t.Fatalf("router_edit_workflow error not actionable: %v", err)
	}
	start := `{"graph":{"nodes":[{"id":"a1","kind":"agent","params":{"prompt":"x","effort":"hight"}}]}}`
	if _, err := toolByName(t, env, "router_start_runflow").Handler(context.Background(), json.RawMessage(start)); err == nil {
		t.Fatal("router_start_runflow accepted bad effort")
	}
}
