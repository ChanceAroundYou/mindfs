package kanban

import (
	"fmt"
	"strings"
)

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
func (r *Runflow) RunflowStatus(rows []RunflowNode, stopped bool) string {
	latest := workflowLatestTopLevelRunflowNodes(rows)
	states := make([]string, 0, len(r.Graph.Nodes))
	for _, node := range r.Graph.Nodes {
		state := effectiveNodeStatus(node.ID, r.NodeStates, latest[node.ID].Status)
		if state == "" {
			state = NodePending
		}
		states = append(states, state)
	}
	return deriveRunflowStatus(states, stopped)
}

// Re-evaluate route reachability independently of materialized skips. A skipped
// predecessor satisfies a join but cannot make an unselected branch reachable.
func checkNodeResumePath(run *Runflow, id string) error {
	if run == nil {
		return fmt.Errorf("missing run")
	}
	incoming := map[string]int{}
	next := map[string][]string{}
	kinds := map[string]string{}
	for _, n := range run.Graph.Nodes {
		kinds[n.ID] = n.Kind
	}
	for _, e := range run.Graph.Edges {
		incoming[e.To]++
		if kinds[e.From] == NodeKindCondition && (run.SelectedRoutes[e.From] == "" || run.SelectedRoutes[e.From] != e.Route) {
			continue
		}
		next[e.From] = append(next[e.From], e.To)
	}
	var queue []string
	for _, n := range run.Graph.Nodes {
		if incoming[n.ID] == 0 {
			queue = append(queue, n.ID)
		}
	}
	seen := map[string]bool{}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if seen[n] {
			continue
		}
		seen[n] = true
		queue = append(queue, next[n]...)
	}
	if !seen[id] {
		return fmt.Errorf("节点 %s 不在当前选中路径", id)
	}
	probe := *run
	probe.NodeStates = map[string]string{}
	for k, v := range run.NodeStates {
		probe.NodeStates[k] = v
	}
	probe.NodeStates[id] = ""
	ready, _, err := EngineReadyNodes(&probe)
	if err != nil {
		return err
	}
	for _, n := range ready {
		if n == id {
			return nil
		}
	}
	return fmt.Errorf("节点 %s 的前置条件尚未满足", id)
}

// WorkflowParkOutputKey 把一个 pending 节点「停在等待上」的诊断写进它的输出。
// 纯引擎据此把 parked 行挡在 ready 集外——这是一份诊断标记，不是第二状态机：
// 能不能执行仍由依赖、PendingAsk、执行事实与资源锁决定。
const WorkflowParkOutputKey = "parked"

// parkRunflowOutput 给等待中的节点输出打上诊断标记，reason 为空时给通用值。
func parkRunflowOutput(output map[string]any, reason string) map[string]any {
	out := map[string]any{}
	for k, v := range output {
		out[k] = v
	}
	if strings.TrimSpace(reason) == "" {
		reason = "awaiting_user"
	}
	out[WorkflowParkOutputKey] = strings.TrimSpace(reason)
	return out
}

// parkProjectionIfParked 把已停行的 park 标记同步进 Run 投影：pending 行只有
// 投影里没有 park 标记才可被引擎启动，所以停在等待上（等用户答复/审批、
// recovery-required）的行必须把标记带进 NodeOutputs，否则调度器会把「等待」
// 当成「可启动」。
func parkProjectionIfParked(run *Runflow, row RunflowNode) {
	if row.Status != RunflowNodePending || !workflowNodeParked(row.Output) {
		return
	}
	if run.NodeOutputs == nil {
		run.NodeOutputs = map[string]map[string]any{}
	}
	merged := map[string]any{}
	for k, v := range run.NodeOutputs[row.NodeID] {
		merged[k] = v
	}
	for k, v := range row.Output {
		merged[k] = v
	}
	run.NodeOutputs[row.NodeID] = merged
}

// workflowNodeParked 判定一个 pending 节点的输出是否带「停在等待上」的诊断：
// park 标记，或模型结果 blocked/silent（旧标记，等价语义）。
func workflowNodeParked(output map[string]any) bool {
	if parked, _ := output[WorkflowParkOutputKey].(string); strings.TrimSpace(parked) != "" {
		return true
	}
	outcome, _ := output["outcome"].(string)
	return outcome == string(WorkflowNodeBlocked) || outcome == string(WorkflowNodeSilent)
}

func hasSuspendedNode(run *Runflow) bool {
	for id, state := range run.NodeStates {
		if state == RunflowNodeCancelled || state == RunflowNodeFail || state == RunflowNodePending && workflowNodeParked(run.NodeOutputs[id]) {
			return true
		}
	}
	return false
}
