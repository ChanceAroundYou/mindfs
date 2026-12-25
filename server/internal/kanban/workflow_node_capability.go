package kanban

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"mindfs/internal/dispatch"
)

// Task 9（2026-11-30）：节点 Connector 能力兼容回退。
//
// 这是**静态**能力表，只登记仓库内可验证的能力：每个 true 都指向实现该能力的
// 文件与符号，每个 false 都表示适配层里没有对应实现。ACP 不在表里 —— 它的能力
// 由运行时握手协商（acp/process_lifecycle.go 的 Prompt/Resume 能力位），没有可
// 静态冻结的取值，因此不能作为「已证明兼容」的候选。
//
// 能力名是节点 params.requires 的取值；未知名字一律 fail closed，不做猜测。

const (
	ConnectorCapabilityCancel        = "cancel"
	ConnectorCapabilityStreaming     = "streaming"
	ConnectorCapabilityMCP           = "mcp"
	ConnectorCapabilitySessionResume = "session_resume"
	ConnectorCapabilityAttachments   = "attachments"
	ConnectorCapabilityUnattended    = "unattended"
)

// workflowConnectorCapabilityTableRevision 会写进冻结依据，便于轨迹审计时知道
// 当时用的是哪一版证据。
const workflowConnectorCapabilityTableRevision = "static-v1"

// workflowConnectorFallbackOrder 同时是确定性回退顺序：首选不兼容时按 claude →
// codex 依次找第一个满足全部必需能力的 Connector。顺序固定，保证同一份配置多次
// 解析得到同一组合。
var workflowConnectorFallbackOrder = []string{"claude", "codex"}

type workflowConnectorCapabilities struct {
	Connector string
	Supported map[string]bool
	Evidence  map[string]string
}

var workflowConnectorCapabilityTable = []workflowConnectorCapabilities{
	{
		Connector: "claude",
		Supported: map[string]bool{
			ConnectorCapabilityCancel:        true,
			ConnectorCapabilityStreaming:     true,
			ConnectorCapabilityMCP:           true,
			ConnectorCapabilitySessionResume: true,
			ConnectorCapabilityAttachments:   false,
			ConnectorCapabilityUnattended:    false,
		},
		Evidence: map[string]string{
			ConnectorCapabilityCancel:        "internal/agent/claude/session.go Interrupt cancels the active turn",
			ConnectorCapabilityStreaming:     "internal/agent/claude/session_open.go WithIncludePartialMessages emits stream deltas",
			ConnectorCapabilityMCP:           "internal/agent/claude/session_open.go WithMcpServer wires MCP servers",
			ConnectorCapabilitySessionResume: "internal/agent/claude/session_open.go WithResume reuses a session id",
			// 适配层没有附件输入路径；权限模式只接受 default/plan，没有自动批准通道。
			ConnectorCapabilityAttachments: "",
			ConnectorCapabilityUnattended:  "",
		},
	},
	{
		Connector: "codex",
		Supported: map[string]bool{
			ConnectorCapabilityCancel:        true,
			ConnectorCapabilityStreaming:     true,
			ConnectorCapabilityMCP:           true,
			ConnectorCapabilitySessionResume: true,
			ConnectorCapabilityAttachments:   false,
			ConnectorCapabilityUnattended:    true,
		},
		Evidence: map[string]string{
			ConnectorCapabilityCancel:        "internal/agent/codex/session.go CancelCurrentTurn cancels the active turn",
			ConnectorCapabilityStreaming:     "internal/agent/codex/session.go RunStreamed forwards stream deltas",
			ConnectorCapabilityMCP:           "internal/agent/codex/session_tools.go handles McpToolCallItem",
			ConnectorCapabilitySessionResume: "internal/agent/codex/session.go ResumeThread reuses a thread id",
			ConnectorCapabilityUnattended:    "internal/agent/codex/session_open.go FullAccess + ApprovalModeNever auto-approve",
			// 适配层没有附件输入路径。
			ConnectorCapabilityAttachments: "",
		},
	},
}

// workflowConnectorCapabilityBasis 是冻结进 RunflowNode / 轨迹的能力依据。JSON 形式
// 便于审计：为什么选了这个 Connector、需要哪些能力、每条能力的证据是什么。
type workflowConnectorCapabilityBasis struct {
	Table        string            `json:"table"`
	Preferred    string            `json:"preferred,omitempty"`
	Connector    string            `json:"connector"`
	Required     []string          `json:"required,omitempty"`
	Fallback     bool              `json:"fallback,omitempty"`
	Evidence     map[string]string `json:"evidence,omitempty"`
	DroppedKnobs bool              `json:"dropped_harness_knobs,omitempty"`
}

func workflowConnectorCapabilitiesFor(name string) (workflowConnectorCapabilities, bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	for _, entry := range workflowConnectorCapabilityTable {
		if entry.Connector == name {
			return entry, true
		}
	}
	return workflowConnectorCapabilities{}, false
}

func isKnownConnectorCapability(name string) bool {
	switch name {
	case ConnectorCapabilityCancel, ConnectorCapabilityStreaming, ConnectorCapabilityMCP,
		ConnectorCapabilitySessionResume, ConnectorCapabilityAttachments, ConnectorCapabilityUnattended:
		return true
	}
	return false
}

func (c workflowConnectorCapabilities) missing(required []string) []string {
	var missing []string
	for _, capability := range required {
		if !c.Supported[capability] {
			missing = append(missing, capability)
		}
	}
	return missing
}

// WorkflowNodeRequiredCapabilities 读取节点 params.requires。接受字符串列表或
// 逗号分隔字符串；名字大小写与空白归一化、去重、排序。未知能力名直接报错：
// 静态表里没有的东西不能当作「应该支持」。
func WorkflowNodeRequiredCapabilities(node WorkflowNode) ([]string, error) {
	raw, ok := node.Params["requires"]
	if !ok || raw == nil {
		return nil, nil
	}
	var names []string
	switch value := raw.(type) {
	case string:
		names = strings.Split(value, ",")
	case []string:
		names = value
	case []any:
		for _, item := range value {
			name, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("node %q params.requires entries must be strings", node.ID)
			}
			names = append(names, name)
		}
	default:
		return nil, fmt.Errorf("node %q params.requires must be a string or a list of strings", node.ID)
	}
	seen := map[string]bool{}
	required := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		if !isKnownConnectorCapability(name) {
			return nil, fmt.Errorf("node %q params.requires names unknown capability %q", node.ID, name)
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		required = append(required, name)
	}
	sort.Strings(required)
	return required, nil
}

// workflowPreferredConnector 取节点 profile 里写的 Connector。agent 优先，
// 没有 agent 时看 harness；两者都空表示「交给默认」，不做假设。
func workflowPreferredConnector(profile WorkflowNodeAgentProfile) string {
	if name := strings.ToLower(strings.TrimSpace(profile.Agent)); name != "" {
		return name
	}
	return strings.ToLower(strings.TrimSpace(profile.Agent))
}

// runflowNodeModelForAttempt derives the model a NEW retry or answered
// attempt must execute with from the *current* Run graph. set_node_model edits
// the graph, so copying the previous row's Model would pin every later attempt
// to the pre-edit value.
//
// The frozen connector on the row still decides which harness runs the attempt:
// a graph model that harness cannot serve (e.g. a Claude alias after a Codex
// capability fallback) keeps the frozen, already-dropped model instead of
// leaking a selector across harnesses. Legacy rows without CapabilityBasis use
// the graph profile directly at execution, so the graph model is returned as is.
func runflowNodeModelForAttempt(run *Runflow, original RunflowNode) string {
	if run == nil {
		return original.Model
	}
	node, ok := run.Graph.node(original.NodeID)
	if !ok {
		return original.Model
	}
	if strings.TrimSpace(original.CapabilityBasis) == "" {
		return run.Graph.AgentProfileFor(node).Model
	}
	// 已冻结的执行没有显式改档时沿用原选择，包括跨 Connector 回退时清空的模型。
	// 服务升级改变常规 Worker 缺省值不能使重试、答复或恢复悄悄换档。
	model := run.Graph.configuredAgentProfile(node).Model
	if model == "" {
		return original.Model
	}
	if isWorkflowHarnessDefault(model) {
		return model
	}
	agent := strings.TrimSpace(original.Agent)
	if strings.EqualFold(agent, NodeAgentAuto) {
		// auto 的清单是它解到的那个 agent 的清单。
		resolved, ok := dispatch.ResolveAgent(model)
		if !ok {
			return original.Model
		}
		agent = resolved
	}
	if agent == "" {
		return model
	}
	if _, err := dispatch.ValidateModel(agent, model); err != nil {
		return original.Model
	}
	return model
}

func marshalWorkflowConnectorBasis(basis workflowConnectorCapabilityBasis) (string, error) {
	encoded, err := json.Marshal(basis)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// workflowFrozenNodeProfile 用 RunflowNode 上冻结的选择覆盖节点 profile 的
// agent/harness/model。mode/effort/fast_service/plan_mode 不属于 Connector 选择，
// 继续取图上的档。没有冻结依据的老行保持原来的行为。
func workflowFrozenNodeProfile(profile WorkflowNodeAgentProfile, runflowNode RunflowNode) WorkflowNodeAgentProfile {
	if strings.TrimSpace(runflowNode.CapabilityBasis) == "" {
		return profile
	}
	// agent 的空值不携带信息：冻结行没点名 agent 时保持图上选定的档，否则节点起来
	// 就报 "agent required"（#47 那一类）。model 的空值**是**有信息的 —— 换
	// Connector 时故意清掉绑定 harness 的模型，避免把 claude 的模型名发给 codex，
	// 所以 model 继续无条件按行执行。
	if agent := strings.TrimSpace(runflowNode.Agent); agent != "" {
		profile.Agent = runflowNode.Agent
	}
	profile.Model = runflowNode.Model
	return profile
}

// ResolveWorkflowNodeConnector 为一个 Agent 节点选择实际执行的 Connector，并返回
// 要冻结的能力依据。
//
//   - 没有能力要求：原样返回节点 profile（保持旧的「直接按 profile 执行」语义），
//     依据里只记录这是无要求冻结。
//   - 有要求：首选 Connector 满足全部能力就保留；否则按固定顺序 claude → codex
//     确定性回退。换 Connector 时只清掉绑定 harness 的 model，避免把 claude 的
//     模型名发给 codex；mode/effort/fast_service/plan_mode 是图级档，保留并继续
//     生效（执行侧由 workflowFrozenNodeProfile 从图上重取）。
//   - 没有任何静态表 Connector 能同时满足全部能力：返回错误（fail closed），错误里
//     列出每个候选缺什么。不得静默降级。
func ResolveWorkflowNodeConnector(profile WorkflowNodeAgentProfile, node WorkflowNode) (WorkflowNodeAgentProfile, string, error) {
	// agent=auto 先解成真实 agent：选 Connector、冻到行上、校验模型清单都得有个
	// 具体的 agent 可依据。解不出来显式失败，不回落默认 agent。
	resolved, err := ResolveNodeAgentProfile(profile)
	if err != nil {
		return WorkflowNodeAgentProfile{}, "", err
	}
	profile = resolved
	required, err := WorkflowNodeRequiredCapabilities(node)
	if err != nil {
		return WorkflowNodeAgentProfile{}, "", err
	}
	preferred := workflowPreferredConnector(profile)
	basis := workflowConnectorCapabilityBasis{
		Table:     workflowConnectorCapabilityTableRevision,
		Preferred: preferred,
		Required:  required,
	}
	if len(required) == 0 {
		basis.Connector = preferred
		if basis.Connector == "" {
			basis.Connector = "inherit"
		}
		encoded, err := marshalWorkflowConnectorBasis(basis)
		if err != nil {
			return WorkflowNodeAgentProfile{}, "", err
		}
		return profile, encoded, nil
	}

	candidates := make([]string, 0, len(workflowConnectorFallbackOrder)+1)
	if preferred != "" {
		candidates = append(candidates, preferred)
	}
	for _, name := range workflowConnectorFallbackOrder {
		if name != preferred {
			candidates = append(candidates, name)
		}
	}

	var gaps []string
	var chosen *workflowConnectorCapabilities
	for _, name := range candidates {
		capabilities, ok := workflowConnectorCapabilitiesFor(name)
		if !ok {
			gaps = append(gaps, fmt.Sprintf("%s: no static capability evidence", name))
			continue
		}
		if missing := capabilities.missing(required); len(missing) > 0 {
			gaps = append(gaps, fmt.Sprintf("%s lacks %s", name, strings.Join(missing, ",")))
			continue
		}
		chosen = &capabilities
		break
	}
	if chosen == nil {
		return WorkflowNodeAgentProfile{}, "", fmt.Errorf(
			"node %q requires capabilities [%s] but no connector supports all of them (fail closed): %s",
			node.ID, strings.Join(required, ","), strings.Join(gaps, "; "))
	}

	resolved = profile
	switch {
	case preferred == "":
		// 没指定 Connector：按静态表顺序选定。只有模型名绑定具体 harness，换
		// Connector 后不能假定适用；mode/effort/fast_service/plan_mode 是图级档，
		// 执行时由 workflowFrozenNodeProfile 继续从图上取，不能丢。
		resolved.Agent = chosen.Connector
		resolved.Model = ""
		basis.DroppedKnobs = profile.Model != ""
	case !strings.EqualFold(chosen.Connector, preferred):
		resolved.Agent = chosen.Connector
		resolved.Model = ""
		basis.Fallback = true
		basis.DroppedKnobs = profile.Model != ""
	}
	basis.Connector = chosen.Connector
	basis.Evidence = make(map[string]string, len(required))
	for _, capability := range required {
		basis.Evidence[capability] = chosen.Evidence[capability]
	}
	encoded, err := marshalWorkflowConnectorBasis(basis)
	if err != nil {
		return WorkflowNodeAgentProfile{}, "", err
	}
	return resolved, encoded, nil
}
