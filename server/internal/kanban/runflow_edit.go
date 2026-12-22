package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Runflow 动态改图的统一规则：未完成节点（可重试、失败、停在等待上的 pending、
// 跳过）与运行中 Agent 节点的 agent/model 配置可编辑；已完成/成功节点保持冻结；
// 条件节点修改后清除选中路由并重算其未完成分支。

// runflowEditReopenable 是编辑路径的「可重开」口径（含 skipped）；与
// runflowEditRetryable（不含 skipped）是两套口径，patch 路径用前者。
// 停在诊断上的 pending 行（等待回答/审批/待核实）可重开；普通 pending（还没跑）
// 不算 —— 它本来就会被新一轮带上。
func runflowEditReopenable(nr RunflowNode) bool {
	switch nr.Status {
	case RunflowNodeFail, RunflowNodeCancelled, RunflowNodeSkipped:
		return true
	case RunflowNodePending:
		return nr.PendingReason != ""
	}
	return false
}

func runflowNodeActive(status string) bool {
	return status == RunflowNodeRunning || status == RunflowNodePending
}

func latestTopLevelStatuses(rows []RunflowNode) map[string]RunflowNode {
	out := map[string]RunflowNode{}
	for _, row := range rows {
		if row.LoopPath != "" || row.Iteration != 0 {
			continue
		}
		if _, ok := out[row.NodeID]; !ok {
			out[row.NodeID] = row
		}
	}
	return out
}

func workflowNodeByIDTopLevel(graph WorkflowDefinition, id string) (WorkflowNode, bool) {
	for _, node := range graph.Nodes {
		if node.ID == id {
			return node, true
		}
	}
	return WorkflowNode{}, false
}

func runflowJSONEqual(a, b any) bool {
	ra, _ := json.Marshal(a)
	rb, _ := json.Marshal(b)
	return string(ra) == string(rb)
}

// workflowNodeConfigOnlyChange reports whether only agent/model config changed
// on an otherwise identical Agent node.
func workflowNodeConfigOnlyChange(old, next WorkflowNode) bool {
	if old.ID != next.ID || old.Name != next.Name || old.Kind != next.Kind || old.Kind != NodeKindAgent {
		return false
	}
	oldParams := make(map[string]any, len(old.Params))
	for k, v := range old.Params {
		oldParams[k] = v
	}
	nextParams := make(map[string]any, len(next.Params))
	for k, v := range next.Params {
		nextParams[k] = v
	}
	for _, key := range []string{"agent", "model"} {
		delete(oldParams, key)
		delete(nextParams, key)
	}
	return runflowJSONEqual(oldParams, nextParams)
}

func configOnlyChangeFields(old, next WorkflowNode) bool {
	normalized := cloneWorkflowNode(old)
	if normalized.Params == nil {
		normalized.Params = map[string]any{}
	}
	for _, key := range []string{"agent", "model"} {
		if v, ok := next.Params[key]; ok {
			normalized.Params[key] = v
		} else {
			delete(normalized.Params, key)
		}
	}
	return runflowJSONEqual(normalized, next)
}

// runflowPatchFrozen 在 patch 路径放宽可编辑节点，但仍把运行中节点的结构性
// 改动留给 validateRunflowPatchEditability 拒绝。
func runflowPatchFrozen(base WorkflowDefinition, rows []RunflowNode, frozen map[string]bool) map[string]bool {
	out := make(map[string]bool, len(frozen))
	for k, v := range frozen {
		out[k] = v
	}
	latest := latestTopLevelStatuses(rows)
	for _, node := range base.Nodes {
		row, hasRow := latest[node.ID]
		if node.Kind == NodeKindCondition {
			delete(out, node.ID)
			continue
		}
		if !hasRow {
			continue
		}
		if runflowEditReopenable(row) {
			delete(out, node.ID)
			continue
		}
		if node.Kind == NodeKindAgent && runflowNodeActive(row.Status) {
			delete(out, node.ID)
			continue
		}
	}
	return out
}

// validateRunflowPatchEditability enforces the narrower rules for running nodes:
// only agent/model config changes are allowed; structural edits/edges require
// stopping the node first.
func validateRunflowPatchEditability(base WorkflowDefinition, patch WorkflowPatch, rows []RunflowNode) *WorkflowPatchError {
	latest := latestTopLevelStatuses(rows)
	nodes := map[string]WorkflowNode{}
	for _, n := range base.Nodes {
		nodes[n.ID] = n
	}
	var issues []WorkflowPatchIssue
	frozenIssue := func(opID, field, nodeID, why string) {
		issues = append(issues, WorkflowPatchIssue{OperationID: opID, Field: field, Message: fmt.Sprintf("node %q is frozen while running: %s", nodeID, why)})
	}
	checkActiveEdge := func(opID, field, from, to, why string) {
		for _, id := range []string{from, to} {
			if row, ok := latest[id]; ok && runflowNodeActive(row.Status) {
				frozenIssue(opID, field, id, why)
			}
		}
	}
	for i, op := range patch.Operations {
		opID := strings.TrimSpace(op.ID)
		if opID == "" {
			opID = fmt.Sprintf("op-%d", i+1)
		}
		if strings.TrimSpace(op.ParentID) != "" {
			continue
		}
		switch op.Op {
		case "update_future_node":
			if op.Node == nil {
				continue
			}
			old, exists := nodes[op.Node.ID]
			if !exists {
				continue
			}
			row, ok := latest[old.ID]
			if !ok || !runflowNodeActive(row.Status) {
				continue
			}
			if old.Kind == NodeKindAgent && op.Node.Kind == NodeKindAgent && configOnlyChangeFields(old, *op.Node) {
				continue
			}
			frozenIssue(opID, "node", old.ID, "only agent/model config can change while running")
		case "remove_future_node":
			if row, ok := latest[op.NodeID]; ok && runflowNodeActive(row.Status) {
				frozenIssue(opID, "node_id", op.NodeID, "stop the node before removing it")
			}
		case "add_edge", "remove_future_edge":
			if op.Edge != nil {
				checkActiveEdge(opID, "edge", op.Edge.From, op.Edge.To, "edge changes require stopping the node")
			}
		}
	}
	if len(issues) == 0 {
		return nil
	}
	return &WorkflowPatchError{Issues: issues}
}

func workflowEdgesFrom(graph WorkflowDefinition, nodeID string) []WorkflowEdge {
	var out []WorkflowEdge
	for _, e := range graph.Edges {
		if e.From == nodeID {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].To != out[j].To {
			return out[i].To < out[j].To
		}
		return out[i].Route < out[j].Route
	})
	return out
}

func workflowDescendants(roots []string, graphs ...WorkflowDefinition) map[string]bool {
	adj := map[string][]string{}
	for _, graph := range graphs {
		for _, e := range graph.Edges {
			adj[e.From] = append(adj[e.From], e.To)
		}
	}
	seen := map[string]bool{}
	queue := append([]string(nil), roots...)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range adj[cur] {
			if seen[next] {
				continue
			}
			seen[next] = true
			queue = append(queue, next)
		}
	}
	return seen
}

// runflowApplyEditResets mutates the run projection after a graph edit:
//   - edited/removed condition nodes get their SelectedRoutes entry cleared and
//     their unselected/skipped descendants reset to pending for recomputation;
//   - edited skipped nodes reset to pending so they can be selected again.
func runflowApplyEditResets(run *Runflow, oldGraph, newGraph WorkflowDefinition, rows []RunflowNode) []string {
	if run == nil {
		return nil
	}
	if run.NodeStates == nil {
		run.NodeStates = map[string]string{}
	}
	if run.NodeOutputs == nil {
		run.NodeOutputs = map[string]map[string]any{}
	}
	if run.SelectedRoutes == nil {
		run.SelectedRoutes = map[string]string{}
	}
	oldNodes := map[string]WorkflowNode{}
	for _, n := range oldGraph.Nodes {
		oldNodes[n.ID] = n
	}
	newNodes := map[string]WorkflowNode{}
	for _, n := range newGraph.Nodes {
		newNodes[n.ID] = n
	}
	latest := latestTopLevelStatuses(rows)
	var triggered []string
	var roots []string
	for id, oldNode := range oldNodes {
		if oldNode.Kind != NodeKindCondition {
			continue
		}
		next, exists := newNodes[id]
		changed := !exists || !runflowJSONEqual(oldNode, next) || !runflowJSONEqual(workflowEdgesFrom(oldGraph, id), workflowEdgesFrom(newGraph, id))
		if !changed {
			continue
		}
		triggered = append(triggered, id)
		roots = append(roots, id)
	}
	for id, next := range newNodes {
		if next.Kind != NodeKindCondition {
			continue
		}
		if _, existed := oldNodes[id]; existed {
			continue
		}
		if run.NodeStates[id] != "" || latest[id].ID != "" {
			triggered = append(triggered, id)
			roots = append(roots, id)
		}
	}
	if len(roots) > 0 {
		desc := workflowDescendants(roots, oldGraph, newGraph)
		for _, id := range roots {
			run.NodeStates[id] = RunflowNodePending
			delete(run.NodeOutputs, id)
			delete(run.SelectedRoutes, id)
		}
		for id := range desc {
			state := run.NodeStates[id]
			if state == "" || state == RunflowNodePending || state == RunflowNodeSkipped {
				run.NodeStates[id] = RunflowNodePending
				delete(run.NodeOutputs, id)
			}
			delete(run.SelectedRoutes, id)
		}
	}
	// 被直接修改的 skipped 节点需要重新判断是否被路由选中。
	for id, next := range newNodes {
		old, existed := oldNodes[id]
		if !existed || runflowJSONEqual(old, next) {
			continue
		}
		if run.NodeStates[id] == RunflowNodeSkipped {
			run.NodeStates[id] = RunflowNodePending
			delete(run.NodeOutputs, id)
		}
	}
	// 被移除的可编辑节点不保留运行投影；下游会被 engine 忽略。成功节点
	// 不会走到这里（冻结校验先拒绝删除）。
	for id := range oldNodes {
		if _, exists := newNodes[id]; exists {
			continue
		}
		if run.NodeStates[id] != RunflowNodeSuccess {
			delete(run.NodeStates, id)
			delete(run.NodeOutputs, id)
			delete(run.SelectedRoutes, id)
		}
	}
	sort.Strings(triggered)
	return triggered
}

// internalTransitionNode returns the RunflowNode for a synchronous node /
// skip recomputation, reusing the existing top-level row when one exists so
// history is not collided with.
func internalTransitionNode(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode) (RunflowNode, error) {
	rows, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return RunflowNode{}, err
	}
	n := workflowTopLevelNode(run, node)
	if prior, ok := latestTopLevelRow(rows, node.ID); ok && run.NodeStates[node.ID] == RunflowNodePending {
		if prior.Status == RunflowNodePending || prior.Status == RunflowNodeSkipped || node.Kind == NodeKindCondition && (prior.Status == RunflowNodeSuccess || prior.Status == RunflowNodePending || prior.Status == RunflowNodeFail) {
			n.ID, n.ExecutionGen = prior.ID, prior.ExecutionGen+1
			n.SessionKey, n.BindingVersion = prior.SessionKey, prior.BindingVersion
		}
	}
	return n, nil
}

func pendingConditionRecompute(run *Runflow) bool {
	if run == nil {
		return false
	}
	for _, state := range run.NodeStates {
		if state == RunflowNodePending {
			return true
		}
	}
	return false
}

// saveEditedRun 在同一事务里提交图、重新排队和审计事件。保留原节点和绑定。
func (s *TaskStore) saveEditedRun(ctx context.Context, run *Runflow, old WorkflowDefinition, rows []RunflowNode, busy func(string) bool) error {
	latest := latestTopLevelStatuses(rows)
	changed := editedRunflowNodeIDs(old, run.Graph)
	newNodeIDs := make(map[string]bool, len(run.Graph.Nodes))
	for _, n := range run.Graph.Nodes {
		newNodeIDs[n.ID] = true
	}
	var removedNodeIDs []string
	for _, n := range old.Nodes {
		if !newNodeIDs[n.ID] {
			removedNodeIDs = append(removedNodeIDs, n.ID)
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, nodeID := range removedNodeIDs {
		if _, err := s.MessageQueueTx(tx).ClearTarget(ctx, MessageTarget{
			TaskID: run.TaskID, Kind: MessageTargetNode, RunflowID: run.ID, NodeID: nodeID,
		}); err != nil {
			return err
		}
	}
	for _, node := range run.Graph.Nodes {
		n, ok := latest[node.ID]
		reactivated := n.Status == RunflowNodeSkipped && run.NodeStates[node.ID] == RunflowNodePending
		if !ok || (!changed[node.ID] && !reactivated) || node.Kind != NodeKindAgent || !runflowEditReopenable(n) {
			continue
		}
		if busy != nil && n.SessionKey != "" && busy(n.SessionKey) {
			return ErrRunflowNodeNotActionable
		}
		now := time.Now().UTC()
		input := map[string]any{"prompt": node.Params["prompt"]}
		if n.SessionKey != "" {
			input[workflowNodeSessionModeKey] = RouterSessionModeContinue
		}
		raw, err := marshalWorkflowJSON(input)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE runflow_nodes SET status=?,pending_reason='',execution_gen=execution_gen+1,model=?,input_json=?,output_json='{}',started_at='',finished_at='',not_before='',updated_at=? WHERE id=? AND run_id=? AND status=? AND execution_gen=? AND session_key=? AND binding_version=?`, RunflowNodePending, runflowNodeModelForAttempt(run, n), raw, now.Format(time.RFC3339Nano), n.ID, run.ID, n.Status, n.ExecutionGen, n.SessionKey, n.BindingVersion)
		if err != nil {
			return err
		}
		if count, err := res.RowsAffected(); err != nil {
			return err
		} else if count != 1 {
			return ErrRunConflict
		}
		run.NodeStates[node.ID] = RunflowNodePending
		delete(run.NodeOutputs, node.ID)
		_, err = appendRunflowEventTx(ctx, tx, RunflowEvent{RunID: run.ID, Type: WorkflowEventNodeRequeued, NodeID: n.NodeID, RunflowNodeID: n.ID, CreatedAt: now, Payload: map[string]any{"reason": "runflow_edit", "previous_status": n.Status, "previous_output": n.Output, "execution_gen": n.ExecutionGen + 1}})
		if err != nil {
			return err
		}
	}
	if err := s.saveRunflowTx(ctx, tx, run); err != nil {
		return err
	}
	return tx.Commit()
}
