package kanban

import (
	"strings"
	"testing"
)

// TestResolveNodeAgentProfileFailsClosed 钉住 auto 的解引用口径：由 model 决定起
// 哪个 agent；解不出来显式报错，不静默回落默认 agent。
func TestResolveNodeAgentProfileFailsClosed(t *testing.T) {
	cases := []struct {
		name    string
		profile WorkflowNodeAgentProfile
		want    string
	}{
		{"claude model", WorkflowNodeAgentProfile{Agent: NodeAgentAuto, Model: "haiku"}, "claude"},
		{"codex model", WorkflowNodeAgentProfile{Agent: NodeAgentAuto, Model: "gpt-6.2-sol"}, "codex"},
		{"full claude id", WorkflowNodeAgentProfile{Agent: NodeAgentAuto, Model: "claude-sonnet-5"}, "claude"},
	}
	for _, tc := range cases {
		resolved, err := ResolveNodeAgentProfile(tc.profile)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if resolved.Agent != tc.want || resolved.Harness != tc.want {
			t.Fatalf("%s: agent=%q harness=%q want %q", tc.name, resolved.Agent, resolved.Harness, tc.want)
		}
	}

	for _, tc := range []struct {
		name     string
		profile  WorkflowNodeAgentProfile
		contains string
	}{
		{"no model", WorkflowNodeAgentProfile{Agent: NodeAgentAuto}, "concrete model"},
		{"model nobody serves", WorkflowNodeAgentProfile{Agent: NodeAgentAuto, Model: "definitely-not-a-model"}, "no manifest agent owns it"},
		{"implicit model", WorkflowNodeAgentProfile{Agent: NodeAgentAuto, Model: "implicit"}, "no manifest agent owns it"},
	} {
		if _, err := ResolveNodeAgentProfile(tc.profile); err == nil {
			t.Fatalf("%s: auto resolved without a basis", tc.name)
		} else if !strings.Contains(err.Error(), tc.contains) {
			t.Fatalf("%s: error not actionable: %v", tc.name, err)
		}
	}

	// 具名 agent 不受影响：auto 只是多一种写法，不是新默认。
	named := WorkflowNodeAgentProfile{Agent: "codex", Model: "definitely-not-a-model"}
	kept, err := ResolveNodeAgentProfile(named)
	if err != nil || kept.Agent != "codex" {
		t.Fatalf("named agent changed: %+v %v", kept, err)
	}
}

// TestConnectorResolutionResolvesAutoBeforeChoosing 钉住冻结口径：auto 必须在选
// Connector 之前解掉，否则行上冻的就是 "auto"，执行期再也解不回来。
func TestConnectorResolutionResolvesAutoBeforeChoosing(t *testing.T) {
	node := WorkflowNode{ID: "a1", Name: "a1", Kind: NodeKindAgent,
		Params: map[string]any{"prompt": "x", "agent": NodeAgentAuto, "model": "haiku"}}
	resolved, basis, err := ResolveWorkflowNodeConnector(
		WorkflowNodeAgentProfile{Agent: NodeAgentAuto, Model: "haiku"}, node)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if resolved.Agent != "claude" {
		t.Fatalf("resolved agent = %q", resolved.Agent)
	}
	if !strings.Contains(basis, "claude") {
		t.Fatalf("basis does not record the resolved agent: %s", basis)
	}
}

// TestModelGuardResolvesAuto 钉住模型闸门对 auto 的口径：auto 的清单是它解到的
// 那个 agent 的清单，解不到就报错，不因为「没有名单」放行。
func TestModelGuardResolvesAuto(t *testing.T) {
	if err := validateWorkflowNodeModel(WorkflowNodeAgentProfile{Agent: NodeAgentAuto, Model: "haiku"}, "", "a1"); err != nil {
		t.Fatalf("valid auto model rejected: %v", err)
	}
	if err := validateWorkflowNodeModel(WorkflowNodeAgentProfile{Agent: NodeAgentAuto, Model: "gpt-5.5"}, "", "a1"); err != nil {
		t.Fatalf("auto with a codex model rejected: %v", err)
	}
	err := validateWorkflowNodeModel(WorkflowNodeAgentProfile{Agent: NodeAgentAuto, Model: "definitely-not-a-model"}, "", "a1")
	if err == nil || !strings.Contains(err.Error(), NodeAgentAuto) {
		t.Fatalf("auto with an unservable model must be rejected, got %v", err)
	}
}
