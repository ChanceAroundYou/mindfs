package kanban

import (
	"fmt"
	"sort"
	"strings"
)

// NodeAgentAuto 是 agent 参数的策略值：由 model 决定起哪个 agent。
// model 的哨兵沿用 workflowModelDefault，不另立第二份名单。
const NodeAgentAuto = "auto"

// WorkflowParamEnums 是节点可选参数的允许值。来源单一：agent 名单来自
// agents.json 的合并层，model 来自该 agent 的 manifest，effort / fast_service
// 来自 agent 侧的同一份名单。空字段 = 该参数没有来源，不校验。
type WorkflowParamEnums struct {
	Agents []string
	// ModelsByAgent 缺这个键 = manifest 里没有它的名单，该 agent 的 model 不校验。
	ModelsByAgent map[string][]string
	Efforts       []string
	FastServices  []string
}

// NodeParamProblem 是一条参数不合法的具体位置。
type NodeParamProblem struct {
	NodeID  string
	Param   string
	Value   string
	Allowed []string
}

func (p NodeParamProblem) String() string {
	// 空值不是「不合法的值」而是「该给没给」：文案要说清缺什么，
	// 否则用户以为是自己填的那个值不行。
	if p.Value == "" {
		return fmt.Sprintf("node %s: %s is required", p.NodeID, p.Param)
	}
	if len(p.Allowed) == 0 {
		return fmt.Sprintf("node %s: %s=%q is not allowed", p.NodeID, p.Param, p.Value)
	}
	return fmt.Sprintf("node %s: %s=%q is not allowed; allowed: %s",
		p.NodeID, p.Param, p.Value, strings.Join(p.Allowed, ", "))
}

// ValidateWorkflowNodeParams 一次报出全部问题，不是首错即停：Router 一轮就能把
// 整张图改对，而不是被同一个错挡一轮又一次。
func ValidateWorkflowNodeParams(d WorkflowDefinition, enums WorkflowParamEnums) []NodeParamProblem {
	var problems []NodeParamProblem
	defaultModel := ""
	if d.Defaults != nil {
		defaultModel = strings.TrimSpace(d.Defaults.Model)
	}
	for _, node := range d.Nodes {
		problems = append(problems, nodeParamProblems(node, defaultModel, enums)...)
		if node.Kind == NodeKindLoop {
			// loop 子图同样是可执行图：坏值藏在里面，一样在启动那一刻才炸。
			problems = append(problems, rawParamProblems(node.Params["graph"], defaultModel, enums)...)
		}
	}
	return problems
}

func nodeParamProblems(node WorkflowNode, defaultModel string, enums WorkflowParamEnums) []NodeParamProblem {
	if node.Kind != NodeKindAgent {
		return nil
	}
	params := node.Params
	var problems []NodeParamProblem
	agent := strings.TrimSpace(stringParam(params, "agent"))
	if agent != "" && len(enums.Agents) > 0 && !paramValueAllowed(enums.Agents, agent) {
		problems = append(problems, NodeParamProblem{NodeID: node.ID, Param: "agent", Value: agent, Allowed: enums.Agents})
	}
	// 没写 agent 时真正起的是默认 agent，model 的名单按它取，不能因为空就跳过。
	lookup := agent
	if lookup == "" {
		lookup = workflowAgentDefault
	}
	problems = append(problems, modelProblems(node.ID, params, lookup, defaultModel, enums)...)
	problems = append(problems, enumProblems(node.ID, params, "effort", enums.Efforts)...)
	problems = append(problems, enumProblems(node.ID, params, "fast_service", enums.FastServices)...)
	// 会话策略的名单是固定的，不从 agent manifest 取，所以单独一条。
	problems = append(problems, SessionStrategyProblems(node.ID, params)...)
	return problems
}

// rawParamProblems 走进 loop 子图。那里的节点是原始 JSON（id / kind / params 都
// 是 any），但可执行性与顶层图等价，坏值同样要在编辑期挡下。
func rawParamProblems(raw any, defaultModel string, enums WorkflowParamEnums) []NodeParamProblem {
	switch v := raw.(type) {
	case map[string]any:
		var problems []NodeParamProblem
		id, _ := v["id"].(string)
		kind, _ := v["kind"].(string)
		params, _ := v["params"].(map[string]any)
		if kind == NodeKindAgent {
			problems = append(problems, nodeParamProblems(
				WorkflowNode{ID: id, Name: id, Kind: kind, Params: params}, defaultModel, enums)...)
		}
		problems = append(problems, rawParamProblems(v["nodes"], defaultModel, enums)...)
		problems = append(problems, rawParamProblems(params["graph"], defaultModel, enums)...)
		return problems
	case []any:
		var problems []NodeParamProblem
		for _, child := range v {
			problems = append(problems, rawParamProblems(child, defaultModel, enums)...)
		}
		return problems
	default:
		return nil
	}
}

func modelProblems(nodeID string, params map[string]any, agent, defaultModel string, enums WorkflowParamEnums) []NodeParamProblem {
	model := strings.TrimSpace(stringParam(params, "model"))
	if model == "" {
		model = defaultModel
	}
	if model == "" || model == workflowModelDefault {
		return nil
	}
	allowed := enums.ModelsByAgent[agent]
	if len(allowed) == 0 {
		return nil
	}
	allowed = append(append([]string{}, allowed...), workflowModelDefault)
	if paramValueAllowed(allowed, model) {
		return nil
	}
	return []NodeParamProblem{{NodeID: nodeID, Param: "model", Value: model, Allowed: allowed}}
}

func enumProblems(nodeID string, params map[string]any, param string, allowed []string) []NodeParamProblem {
	if len(allowed) == 0 {
		return nil
	}
	value := strings.TrimSpace(stringParam(params, param))
	if value == "" || paramValueAllowed(allowed, value) {
		return nil
	}
	return []NodeParamProblem{{NodeID: nodeID, Param: param, Value: value, Allowed: allowed}}
}

func stringParam(params map[string]any, key string) string {
	value, _ := params[key].(string)
	return value
}

func paramValueAllowed(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

// nodeParamProblemsText 把问题拼成 Router 一轮内可自改的一句话。
func nodeParamProblemsText(problems []NodeParamProblem) string {
	if len(problems) == 0 {
		return ""
	}
	sort.SliceStable(problems, func(i, j int) bool {
		if problems[i].NodeID != problems[j].NodeID {
			return problems[i].NodeID < problems[j].NodeID
		}
		return problems[i].Param < problems[j].Param
	})
	parts := make([]string, 0, len(problems))
	for _, p := range problems {
		parts = append(parts, p.String())
	}
	return strings.Join(parts, "; ")
}
