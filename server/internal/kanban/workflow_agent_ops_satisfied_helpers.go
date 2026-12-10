package kanban

import "encoding/json"

func workflowNodeJSONEqual(a, b WorkflowNode) bool {
	left := cloneWorkflowNode(a)
	right := cloneWorkflowNode(b)
	lb, err := json.Marshal(left)
	if err != nil {
		return false
	}
	rb, err := json.Marshal(right)
	if err != nil {
		return false
	}
	return string(lb) == string(rb)
}

func workflowEdgePresent(edges []WorkflowEdge, target WorkflowEdge) bool {
	for _, e := range edges {
		if e == target {
			return true
		}
	}
	return false
}
