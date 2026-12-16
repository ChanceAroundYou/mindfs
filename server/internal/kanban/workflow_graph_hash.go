package kanban

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
)

// WorkflowGraphHash 给运行图一个稳定的身份：节点/边按 ID 排序后再序列化，
// 因此「同一张图、不同书写顺序」得到同一个指纹，而改 prompt、改连线、改契约
// 或改默认档都会得到新指纹。它落库到 workflow_runs.graph_hash，随 Run 读出。
func WorkflowGraphHash(def WorkflowDefinition) string {
	nodes := append([]WorkflowNode(nil), def.Nodes...)
	sort.SliceStable(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	edges := append([]WorkflowEdge(nil), def.Edges...)
	sort.SliceStable(edges, func(i, j int) bool {
		if edges[i].From != edges[j].From {
			return edges[i].From < edges[j].From
		}
		if edges[i].To != edges[j].To {
			return edges[i].To < edges[j].To
		}
		return edges[i].Route < edges[j].Route
	})
	if nodes == nil {
		nodes = []WorkflowNode{}
	}
	if edges == nil {
		edges = []WorkflowEdge{}
	}
	payload, err := json.Marshal(struct {
		Nodes      []WorkflowNode      `json:"nodes"`
		Edges      []WorkflowEdge      `json:"edges"`
		RootID     string              `json:"root_id,omitempty"`
		Completion *CompletionContract `json:"completion,omitempty"`
		Defaults   *WorkflowDefaults   `json:"defaults,omitempty"`
	}{nodes, edges, def.RootID, def.Completion, def.Defaults})
	if err != nil {
		// 图里的值都来自 JSON 反序列化，正常不可能失败；真失败时退化为空指纹，
		// 让保存路径继续跑，而不是把一个只读指纹变成写失败。
		return ""
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}
