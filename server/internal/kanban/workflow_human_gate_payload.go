package kanban

import "strings"

// upstreamOutputSummaries 按边顺序列出入边节点的可读产出。直接用 run 上的
// 投影（NodeOutputs）而不是回查 RunflowNode 行：投影就是执行引擎给下游看的同一份
// 事实，边遍历顺序稳定，重复数据源只会把两边的口径拉开。
func upstreamOutputSummaries(run *Runflow, nodeID string) []map[string]string {
	if run == nil {
		return nil
	}
	var out []map[string]string
	for _, edge := range run.Graph.Edges {
		if edge.To != nodeID {
			continue
		}
		from, ok := run.Graph.node(edge.From)
		if !ok {
			continue
		}
		output := run.NodeOutputs[edge.From]
		if len(output) == 0 {
			continue
		}
		summary := runflowNodeOutputSummary(RunflowNode{NodeID: edge.From, Output: output})
		if summary == "" {
			continue
		}
		name := strings.TrimSpace(from.Name)
		if name == "" {
			name = from.ID
		}
		out = append(out, map[string]string{
			"graph_node_id": edge.From,
			"name":          name,
			"summary":       summary,
		})
	}
	return out
}
