package kanban

import (
	"strings"
	"testing"
)

func testParamEnums() WorkflowParamEnums {
	return WorkflowParamEnums{
		Agents:        []string{"claude", "codex", NodeAgentAuto},
		ModelsByAgent: map[string][]string{"claude": {"sonnet", "opus"}, "codex": {"gpt-5"}},
		Efforts:       []string{"low", "medium", "high"},
		FastServices:  []string{"on", "off"},
	}
}

func agentNode(id string, params map[string]any) WorkflowNode {
	return WorkflowNode{ID: id, Name: id, Kind: NodeKindAgent, Params: params}
}

func problemFor(problems []NodeParamProblem, param string) (NodeParamProblem, bool) {
	for _, p := range problems {
		if p.Param == param {
			return p, true
		}
	}
	return NodeParamProblem{}, false
}

func TestNodeParamsReportEveryBadValue(t *testing.T) {
	d := WorkflowDefinition{Nodes: []WorkflowNode{
		agentNode("a1", map[string]any{
			"agent": "claude", "model": "sonnet-9", "effort": "hight", "fast_service": "yes",
		}),
	}}
	problems := ValidateWorkflowNodeParams(d, testParamEnums())
	if len(problems) != 3 {
		t.Fatalf("want 3 problems, got %d: %+v", len(problems), problems)
	}
	for _, param := range []string{"model", "effort", "fast_service"} {
		p, ok := problemFor(problems, param)
		if !ok {
			t.Fatalf("no problem for %q in %+v", param, problems)
		}
		if !strings.Contains(p.String(), "allowed: ") {
			t.Fatalf("%s problem has no allowed list: %s", param, p)
		}
	}
	if p, _ := problemFor(problems, "model"); !strings.Contains(p.String(), "sonnet, opus") {
		t.Fatalf("model allowed list wrong: %s", p)
	}
}

func TestNodeParamsAcceptSentinelsAndDefaults(t *testing.T) {
	d := WorkflowDefinition{
		Defaults: &WorkflowDefaults{Model: "opus"},
		Nodes: []WorkflowNode{
			agentNode("a1", map[string]any{"prompt": "x"}),
			agentNode("a2", map[string]any{"agent": NodeAgentAuto, "model": workflowModelDefault}),
			agentNode("a3", map[string]any{"agent": "codex", "model": "gpt-5", "effort": "high", "fast_service": "off"}),
		},
	}
	if problems := ValidateWorkflowNodeParams(d, testParamEnums()); len(problems) != 0 {
		t.Fatalf("valid graph reported problems: %+v", problems)
	}
}

func TestNodeParamsCheckWorkflowDefaultModel(t *testing.T) {
	d := WorkflowDefinition{
		Defaults: &WorkflowDefaults{Model: "haiku"},
		Nodes:    []WorkflowNode{agentNode("a1", map[string]any{"prompt": "x"})},
	}
	problems := ValidateWorkflowNodeParams(d, testParamEnums())
	if len(problems) != 1 || problems[0].Param != "model" || problems[0].Value != "haiku" {
		t.Fatalf("workflow default model not validated: %+v", problems)
	}
}

func TestNodeParamsLookUpModelByResolvedAgent(t *testing.T) {
	d := WorkflowDefinition{Nodes: []WorkflowNode{
		agentNode("a1", map[string]any{"model": "gpt-5"}),
	}}
	problems := ValidateWorkflowNodeParams(d, testParamEnums())
	if len(problems) != 1 || problems[0].Value != "gpt-5" {
		t.Fatalf("default-agent model not checked: %+v", problems)
	}
	if !strings.Contains(problems[0].String(), "sonnet, opus") {
		t.Fatalf("model list came from the wrong agent: %s", problems[0])
	}
}

func TestNodeParamsWalkLoopInnerGraph(t *testing.T) {
	inner := map[string]any{
		"id":     "step",
		"kind":   NodeKindAgent,
		"params": map[string]any{"prompt": "x", "model": "sonnet-9"},
	}
	loop := WorkflowNode{ID: "loop", Name: "loop", Kind: NodeKindLoop, Params: map[string]any{"graph": inner}}
	problems := ValidateWorkflowNodeParams(WorkflowDefinition{Nodes: []WorkflowNode{loop}}, testParamEnums())
	if len(problems) != 1 || problems[0].NodeID != "step" {
		t.Fatalf("inner loop node not validated: %+v", problems)
	}
}

// TestNodeParamEnumSourceIsSingleSourced 钉住枚举来源：agent 名单里必有 auto，
// effort / fast_service 直接取 agent 侧的唯一名单，不是第二份手抄名单。
func TestNodeParamEnumSourceIsSingleSourced(t *testing.T) {
	enums := nodeParamEnumSource()
	if !paramValueAllowed(enums.Agents, NodeAgentAuto) {
		t.Fatalf("agent list missing %q: %v", NodeAgentAuto, enums.Agents)
	}
	if len(enums.Efforts) == 0 || !paramValueAllowed(enums.Efforts, "high") {
		t.Fatalf("effort list not from the agent source: %v", enums.Efforts)
	}
	if !paramValueAllowed(enums.FastServices, "on") || !paramValueAllowed(enums.FastServices, "off") {
		t.Fatalf("fast_service list not from the agent source: %v", enums.FastServices)
	}
	// auto 的模型名单是各 agent 清单的并集：没有它，「auto + 拼错的 model」会一路
	// 放到执行期才炸。
	if !paramValueAllowed(enums.ModelsByAgent[NodeAgentAuto], "sonnet") {
		t.Fatalf("auto model list missing a claude model: %v", enums.ModelsByAgent[NodeAgentAuto])
	}
}
