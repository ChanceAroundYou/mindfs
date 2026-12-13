package kanban

// workflowNodeKinds 展开顶层节点与 Loop 内部节点，供按类型挑节点用。
// service_activities.go 触到 500 行硬线，函数整体移到这里。
func workflowNodeKinds(run *WorkflowRun) map[string]string {
	kinds := map[string]string{}
	if run == nil {
		return kinds
	}
	for _, node := range run.Graph.Nodes {
		kinds[node.ID] = node.Kind
		if node.Kind != NodeKindLoop {
			continue
		}
		if inner, err := workflowLoopGraph(node); err == nil {
			for _, innerNode := range inner.Nodes {
				kinds[innerNode.ID] = innerNode.Kind
			}
		}
	}
	return kinds
}
