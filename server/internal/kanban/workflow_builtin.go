package kanban

import "strings"

// WorkflowBuiltInID 是内置单节点 Workflow 的系统保留 id。普通留言与显式
// 「不用 workflow」都从它开一个 Runflow；它不进用户 workflow 目录，不可编辑、
// 不可删除、不可被另存覆盖。执行档（agent/model/effort 等）是运行参数，
// 写进 Runflow 快照，不改这个定义。
const WorkflowBuiltInID = "wf-builtin-single-agent"

// IsBuiltInWorkflowID 报告 id 是否是内置 Workflow 的保留 id。
func IsBuiltInWorkflowID(id string) bool {
	return strings.TrimSpace(id) == WorkflowBuiltInID
}

// BuiltinWorkflowDefinition 返回固定的单 Agent 节点定义。节点 prompt 是
// {previous_input}，运行期解析为触发本轮的用户留言；调用方可以用简报覆盖它。
func BuiltinWorkflowDefinition() WorkflowDefinition {
	return WorkflowDefinition{
		Nodes: []WorkflowNode{{
			ID:   "start",
			Name: "普通对话",
			Kind: NodeKindAgent,
			Params: map[string]any{
				"prompt":           "{previous_input}",
				"writes_workspace": true,
				// 不声明 session_strategy：普通留言要在任务主会话里接着说，而主会话
				// key 只有跑起来才知道，由 builtinMainSessionJoin 在执行期解析成显式
				// specified_session（plan §8.1 只保留两种用户可选取值）。
			},
		}},
	}
}

// builtinWorkflowGraph 返回这一轮的运行图：内置定义的副本 + 本轮执行档与简报。
// selection 是运行参数（写进 Runflow 快照），不是定义变化。
func builtinWorkflowGraph(selection TurnSelection, promptOverride string) WorkflowDefinition {
	graph := cloneGraph(BuiltinWorkflowDefinition())
	node := &graph.Nodes[0]
	sel := selection.normalized()
	for key, value := range map[string]string{
		"agent":        sel.Agent,
		"model":        sel.Model,
		"effort":       sel.Effort,
		"fast_service": sel.FastService,
		"mode":         sel.Mode,
	} {
		if v := strings.TrimSpace(value); v != "" {
			node.Params[key] = v
		}
	}
	if v := strings.TrimSpace(promptOverride); v != "" {
		node.Params["prompt"] = v
	}
	return graph
}
