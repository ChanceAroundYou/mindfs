package kanban

import "fmt"

const (
	NodePending   = "pending"
	NodeRunning   = "running"
	NodeSuccess   = "success"
	NodeFail      = "fail"
	NodeSkipped   = "skipped"
	NodeCancelled = "cancelled"
)

// Caller supplies one state per graph node, including skipped branches but
// excluding nodes removed by later edits. Stopping is local to this graph.
func deriveRunflowStatus(states []string, stopped bool) string {
	if stopped {
		return "cancelled"
	}
	var failed, waiting, blocked, progressed bool
	for _, state := range states {
		switch state {
		case NodeRunning:
			return "running"
		case NodeFail:
			failed = true
		case NodeSuccess, NodeSkipped:
			progressed = true
		case NodePending:
			waiting = true
		default:
			blocked = true // cancelled required node or incomplete projection
		}
	}
	switch {
	case failed:
		return "fail"
	case blocked || !progressed:
		return "pending"
	case waiting:
		return "running"
	default:
		return "success"
	}
}

// A resume makes work eligible, never running. The scheduler must still
// acquire the session and workspace and check dependencies and open asks.
func resumeNodeState(state string, reopen, restore, selected bool) (string, error) {
	if !selected {
		return "", fmt.Errorf("当前路由未选中此节点，请先调整运行图")
	}
	switch state {
	case NodeRunning:
		return NodeRunning, nil
	case NodeSuccess:
		if !reopen {
			return "", fmt.Errorf("节点已完成，需明确指定 reopen 才可重新执行")
		}
	case NodeCancelled:
		if !restore {
			return "", fmt.Errorf("节点已取消，需明确指定 restore 才可恢复")
		}
	case NodePending, NodeFail, NodeSkipped:
	default:
		return "", fmt.Errorf("无法继续状态为 %q 的节点，请先核实执行事实", state)
	}
	return NodePending, nil
}

// RunflowStatus projects only the currently selected graph revision. An old
// graph node with the same name in another run cannot contribute evidence.
func (r *WorkflowRun) RunflowStatus(rows []NodeRun, stopped bool) string {
	latest := workflowLatestTopLevelNodeRuns(rows)
	states := make([]string, 0, len(r.Graph.Nodes))
	for _, node := range r.Graph.Nodes {
		state := effectiveNodeStatus(node.ID, r.NodeStates, latest[node.ID].Status)
		switch state {
		case NodeRunQueued, NodeRunWaitingUser, NodeRunUnknown, "":
			state = NodePending
		}
		states = append(states, state)
	}
	return deriveRunflowStatus(states, stopped)
}
