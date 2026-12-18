package kanban

import (
	"fmt"
	"strings"
	"testing"
)

// TestNodeParamsNoLongerCarryHarness 钉住 harness 不再是节点参数：它和 agent
// 是同一个名字，读回来只会制造「两处填、填不一致」。
func TestNodeParamsNoLongerCarryHarness(t *testing.T) {
	profile := WorkflowNodeAgentProfileOf(WorkflowNode{
		ID: "a1", Kind: NodeKindAgent,
		Params: map[string]any{"agent": "codex", "harness": "claude"},
	})
	if profile.Agent != "codex" {
		t.Fatalf("agent = %q", profile.Agent)
	}
	// 写了 harness 与不写必须得到同一个档：harness 不再影响执行。
	plain := WorkflowNodeAgentProfileOf(WorkflowNode{ID: "a1", Kind: NodeKindAgent,
		Params: map[string]any{"agent": "codex"}})
	if fmt.Sprintf("%+v", profile) != fmt.Sprintf("%+v", plain) {
		t.Fatalf("harness still shapes the profile: %+v vs %+v", profile, plain)
	}
}

// TestAuthoringRejectsHarnessParam 作者态拒掉旧写法，而不是悄悄忽略：静默忽略会
// 让人以为 harness 还生效。
func TestAuthoringRejectsHarnessParam(t *testing.T) {
	d := WorkflowDefinition{Nodes: []WorkflowNode{
		agentNode("a1", map[string]any{"prompt": "x", "harness": "claude"}),
		agentNode("a2", map[string]any{"prompt": "y"}),
	}}
	err := ValidateWorkflowDefinitionForAuthoring(d)
	if err == nil || !strings.Contains(err.Error(), "params.harness") {
		t.Fatalf("authoring accepted params.harness: %v", err)
	}
}
