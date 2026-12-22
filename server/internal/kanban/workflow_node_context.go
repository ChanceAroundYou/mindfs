package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// 节点间上下文传递：Agent 节点默认拿到直接上游的简化产出（summary）；节点可以
// 用 params.context_in 选择要注入的结构化字段。
//
// context_in 的冻结形状（自由度改造，看板 #200）：
//
//	"context_in": [
//	  {"from": "plan", "select": ["summary", "data.files"]}
//	]
//
// 单个对象与对象数组都接受；select 是输出 map 里的点分路径。任何解析失败都只
// 降级（回落到默认上游 summary 或给一条「暂无产出」提示），绝不把上下文选择
// 失败变成节点硬错误——否则一次缺字段就会触发整节点重跑。
//
// 旧的 {previous_output} 运行时占位符已移除：上下文由运行时隐式注入，历史
// prompt 里的字面量按普通文本保留，作者态校验会提示改用 context_in。
const (
	// 单个上游节点的上下文上限；超出部分截断并显式标注。
	workflowContextPerParentLimit = 12000
	// 多个上游加起来的预算；分支收敛时入边可能很多。
	workflowContextTotalLimit = 24000
)

// workflowContextSelection 是 context_in 里的一条选择。
type workflowContextSelection struct {
	From   string
	Select []string
}

// withWorkflowNodeContext 把上游上下文拼到节点 prompt 后面；没有可注入内容时
// 原样返回。所有失败都在内部降级，调用方拿不到 error。
func withWorkflowNodeContext(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, runflowNode RunflowNode, prompt string) string {
	block := workflowNodeContextBlock(ctx, store, run, node, runflowNode)
	if block == "" {
		return prompt
	}
	return prompt + "\n\n## 上游上下文\n" + block
}

// workflowNodeContextBlock 构造上下文正文。返回空串表示没有可注入内容。
func workflowNodeContextBlock(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, runflowNode RunflowNode) string {
	if run == nil {
		return ""
	}
	graph, outputs := workflowContextProjection(ctx, store, run, runflowNode)
	selections, ok := parseWorkflowContextIn(node.Params["context_in"])
	if !ok || len(selections) == 0 {
		return renderDirectUpstreamSummaries(graph, outputs, node.ID)
	}
	return renderWorkflowContextSelections(graph, outputs, selections)
}

// parseWorkflowContextIn 宽松解析 context_in：对象或对象数组；缺 from 的条目
// 忽略。ok=false 表示整体不可用，调用方回落默认上游 summary。
func parseWorkflowContextIn(raw any) ([]workflowContextSelection, bool) {
	if raw == nil {
		return nil, false
	}
	items := make([]any, 0, 1)
	switch v := raw.(type) {
	case map[string]any:
		items = append(items, v)
	case []any:
		items = append(items, v...)
	default:
		return nil, false
	}
	out := make([]workflowContextSelection, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		from, _ := m["from"].(string)
		from = strings.TrimSpace(from)
		if from == "" {
			continue
		}
		out = append(out, workflowContextSelection{From: from, Select: parseWorkflowContextSelect(m["select"])})
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func parseWorkflowContextSelect(raw any) []string {
	switch v := raw.(type) {
	case string:
		if s := strings.TrimSpace(v); s != "" {
			return []string{s}
		}
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	}
	return nil
}

// renderDirectUpstreamSummaries 是默认行为：只看直接上游的简化产出。
func renderDirectUpstreamSummaries(graph WorkflowDefinition, outputs map[string]map[string]any, nodeID string) string {
	incoming := incomingWorkflowEdges(graph, nodeID)
	blocks := make([]string, 0, len(incoming))
	total := 0
	for _, edge := range incoming {
		summary := runflowNodeOutputSummary(RunflowNode{NodeID: edge.From, Output: outputs[edge.From]})
		if summary == "" {
			continue
		}
		budget := workflowContextPerParentLimit
		if rest := workflowContextTotalLimit - total; rest < budget {
			budget = rest
		}
		if budget <= 0 {
			break
		}
		text := truncateRouterText(summary, budget)
		total += len(text)
		blocks = append(blocks, "「"+workflowNodeDisplayName(graph, edge.From)+"」的产出：\n"+text)
	}
	return strings.Join(blocks, "\n\n")
}

// renderWorkflowContextSelections 只注入选中的结构化字段；缺失的字段静默跳过，
// 目标节点没有产出时给一条简短提示。
func renderWorkflowContextSelections(graph WorkflowDefinition, outputs map[string]map[string]any, selections []workflowContextSelection) string {
	blocks := make([]string, 0, len(selections))
	total := 0
	for _, selection := range selections {
		name := workflowNodeDisplayName(graph, selection.From)
		output := outputs[selection.From]
		if len(output) == 0 {
			blocks = append(blocks, fmt.Sprintf("「%s」暂无产出。", name))
			continue
		}
		fields := selectWorkflowContextFields(output, selection.Select)
		if len(fields) == 0 {
			blocks = append(blocks, fmt.Sprintf("「%s」暂无产出。", name))
			continue
		}
		budget := workflowContextPerParentLimit
		if rest := workflowContextTotalLimit - total; rest < budget {
			budget = rest
		}
		if budget <= 0 {
			break
		}
		body := truncateRouterText(strings.Join(fields, "\n"), budget)
		total += len(body)
		blocks = append(blocks, "「"+name+"」的产出：\n"+body)
	}
	return strings.Join(blocks, "\n\n")
}

// selectWorkflowContextFields 按点分路径取值。select 为空时取整份输出。
func selectWorkflowContextFields(output map[string]any, selectPaths []string) []string {
	if len(selectPaths) == 0 {
		return []string{renderWorkflowContextValue(output)}
	}
	fields := make([]string, 0, len(selectPaths))
	for _, path := range selectPaths {
		value, ok := lookupPath(output, path)
		if !ok {
			continue
		}
		rendered := renderWorkflowContextValue(value)
		if strings.TrimSpace(rendered) == "" {
			continue
		}
		if len(selectPaths) == 1 {
			fields = append(fields, rendered)
			continue
		}
		fields = append(fields, path+": "+rendered)
	}
	return fields
}

// renderWorkflowContextValue 宽松读取结构化值：标量直出，复合值转 JSON；字符串
// 里包着的 JSON 也尝试解开（模型经常把结构化结果写成字符串）。
func renderWorkflowContextValue(value any) string {
	if text, ok := value.(string); ok {
		trimmed := strings.TrimSpace(text)
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			var parsed any
			if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
				return renderWorkflowContextValue(parsed)
			}
		}
		return text
	}
	switch value.(type) {
	case map[string]any, []any:
		if encoded, err := json.Marshal(value); err == nil {
			return string(encoded)
		}
	}
	return fmt.Sprint(value)
}

func incomingWorkflowEdges(graph WorkflowDefinition, nodeID string) []WorkflowEdge {
	incoming := make([]WorkflowEdge, 0, 2)
	for _, edge := range graph.Edges {
		if edge.To == nodeID {
			incoming = append(incoming, edge)
		}
	}
	return incoming
}

// workflowContextProjection 返回「这个节点所属的图」以及它的产出投影。顶层节点
// 直接读 run；Loop 内部节点读当前迭代的子运行投影。任何解析失败都退回顶层
// 投影，不阻断节点执行。
func workflowContextProjection(ctx context.Context, store *TaskStore, run *Runflow, runflowNode RunflowNode) (WorkflowDefinition, map[string]map[string]any) {
	loopPath := strings.TrimSpace(runflowNode.LoopPath)
	if loopPath == "" {
		return run.Graph, run.NodeOutputs
	}
	loopNode, ok := run.Graph.node(loopPath)
	if !ok {
		return run.Graph, run.NodeOutputs
	}
	inner, err := workflowLoopGraph(loopNode)
	if err != nil {
		return run.Graph, run.NodeOutputs
	}
	rows, err := listRunflowNodesOrNil(ctx, store, run.ID)
	if err != nil {
		return run.Graph, run.NodeOutputs
	}
	iteration := runflowNode.Iteration
	if iteration <= 0 {
		iteration = 1
	}
	sub := workflowLoopIterationRun(inner, rows, loopPath, iteration)
	return sub.Graph, sub.NodeOutputs
}

// workflowNodeDisplayName 与审批卡一致：优先节点名，缺失时退回 id。
func workflowNodeDisplayName(graph WorkflowDefinition, nodeID string) string {
	if node, ok := graph.node(nodeID); ok {
		if name := strings.TrimSpace(node.Name); name != "" {
			return name
		}
	}
	return nodeID
}

func listRunflowNodesOrNil(ctx context.Context, store *TaskStore, runID string) ([]RunflowNode, error) {
	if store == nil {
		return nil, nil
	}
	runs, err := store.ListRunflowNodes(ctx, runID)
	if err != nil {
		return nil, err
	}
	return runs, nil
}
