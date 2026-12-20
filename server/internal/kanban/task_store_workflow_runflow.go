package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Runflow 快照持久化与编辑（Runflow 改造 2026-12-17）：Runflow 是数据面的运行
// 实例，从控制面 Workflow 快照而来；这里的保存/编辑只动快照，不回流定义。

func (s *TaskStore) SaveWorkflowRun(ctx context.Context, run *WorkflowRun) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.saveWorkflowRunTx(ctx, tx, run); err != nil {
		return err
	}
	return tx.Commit()
}

// SaveWorkflowRunWithEvent applies a run projection update and its ledger event
// in one transaction (D13: a projection never moves without its typed event).
func (s *TaskStore) SaveWorkflowRunWithEvent(ctx context.Context, run *WorkflowRun, ev WorkflowRunEvent) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.saveWorkflowRunTx(ctx, tx, run); err != nil {
		return err
	}
	ev.RunID = run.ID
	if _, err := appendWorkflowRunEventTx(ctx, tx, ev); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *TaskStore) saveWorkflowRunTx(ctx context.Context, tx *sql.Tx, run *WorkflowRun) error {
	if run == nil {
		return errors.New("workflow run required")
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
	if run.LoopState == nil {
		run.LoopState = map[string]*LoopState{}
	}
	if run.LoopExitExpr == nil {
		run.LoopExitExpr = map[string]string{}
	}
	graph, err := marshalWorkflowJSON(run.Graph)
	if err != nil {
		return err
	}
	states, err := marshalWorkflowJSON(run.NodeStates)
	if err != nil {
		return err
	}
	outputs, err := marshalWorkflowJSON(run.NodeOutputs)
	if err != nil {
		return err
	}
	routes, err := marshalWorkflowJSON(run.SelectedRoutes)
	if err != nil {
		return err
	}
	loops, err := marshalWorkflowJSON(run.LoopState)
	if err != nil {
		return err
	}
	exits, err := marshalWorkflowJSON(run.LoopExitExpr)
	if err != nil {
		return err
	}
	var rev int
	var persistedGraph string
	if err := tx.QueryRowContext(ctx, `SELECT revision,graph_json FROM workflow_runs WHERE id=?`, run.ID).Scan(&rev, &persistedGraph); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrWorkflowRunNotFound
		}
		return err
	}
	if rev != run.Revision {
		return ErrRunConflict
	}
	// 所有保存路径（引擎推进、恢复、图编辑）最终都汇到这里，所以完成契约的
	// 冻结守卫放在这一层：任何一条路径都不可能把契约改掉或悄悄抹掉。
	if completionContractHash(completionContractOfGraphJSON(persistedGraph)) != completionContractHash(run.Graph.Completion) {
		return errors.New("完成契约不能在中途修改：请开新一轮 Run")
	}
	now := time.Now().UTC()
	run.GraphHash = WorkflowGraphHash(run.Graph)
	if err := s.updateWorkflowRunRow(ctx, tx, run, now.Format(time.RFC3339Nano), graph, states, outputs, routes, loops, exits); err != nil {
		return err
	}
	run.Revision++
	run.UpdatedAt = now
	return nil
}

// sqlExec 是执行 seam 的最小面：*sql.Tx 满足它，测试可以伪造「0 行更新」。
type sqlExec interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// updateWorkflowRunRow 执行 CAS UPDATE 并检查行数。SELECT 预检与 UPDATE 不是原子
// 的：并发写者可能在两者之间推进 revision。SQLite WAL 下这通常表现为 BUSY 错误，
// 但其他驱动可能静默返回 0 行 —— 一律按冲突处理，绝不让陈旧 revision 悄悄写入。
func (s *TaskStore) updateWorkflowRunRow(ctx context.Context, ex sqlExec, run *WorkflowRun, nowStr, graph, states, outputs, routes, loops, exits string) error {
	res, err := ex.ExecContext(ctx, `UPDATE workflow_runs SET revision=revision+1,graph_json=?,graph_hash=?,node_states_json=?,node_outputs_json=?,selected_routes_json=?,loop_state_json=?,loop_exit_expr_json=?,updated_at=? WHERE id=? AND revision=?`, graph, run.GraphHash, states, outputs, routes, loops, exits, nowStr, run.ID, run.Revision)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrRunConflict
	}
	return nil
}
func (s *TaskStore) EditWorkflowRunGraph(ctx context.Context, runID string, baseRevision int, graph WorkflowDefinition) error {
	return s.editWorkflowRunGraph(ctx, runID, baseRevision, graph, nil)
}
func (s *TaskStore) editWorkflowRunGraph(ctx context.Context, runID string, baseRevision int, graph WorkflowDefinition, busy func(string) bool) error {
	if err := ValidateWorkflowDefinition(graph); err != nil {
		return err
	}
	run, err := s.WorkflowRunByID(ctx, runID)
	if err != nil {
		return err
	}
	if run.Revision != baseRevision {
		return ErrRunConflict
	}
	// 运行图是创建点绑定完成的快照。只检查新增或改动的节点：未改动的节点
	// 即使带着历史字面量也不再回头判定；新增/改动的参数里出现任何 {param.*}
	// 都拒绝，避免把模板写回已绑定的运行图。
	storedNodes := make(map[string]WorkflowNode, len(run.Graph.Nodes))
	for _, node := range run.Graph.Nodes {
		storedNodes[node.ID] = node
	}
	for _, node := range graph.Nodes {
		if old, ok := storedNodes[node.ID]; ok && workflowNodeParamsEquivalent(old, node) {
			continue
		}
		if workflowParamsContainParameterPlaceholder(node.Params) {
			return fmt.Errorf("%s：节点 %s 的参数含 {param.*}", workflowRunBoundSnapshotMessage, node.ID)
		}
	}
	// 模型与 harness 的兼容性也在写入期判，和 set_node_model、patch_run 一条规矩。
	// 只跑结构性校验的话，不兼容的模型能直接落库，等下一个 attempt 起来才炸
	// （#47 那一类）。执行档按图上 agent 加这一行冻结的口径算，与执行器同一套。
	nodeRunRows, err := s.ListWorkflowNodeRuns(ctx, run.ID)
	if err != nil {
		return err
	}
	latestByNode := latestTopLevelStatuses(nodeRunRows)
	for _, node := range graph.Nodes {
		old, existed := storedNodes[node.ID]
		if existed && workflowNodeParamsEquivalent(old, node) {
			continue
		}
		profile := graph.AgentProfileFor(node)
		configOnlyActive := existed && node.Kind == NodeKindAgent &&
			configOnlyChangeFields(old, node) &&
			(runflowNodeActive(latestByNode[node.ID].Status) || runflowNodeActive(run.NodeStates[node.ID]))
		if latest, ok := latestTopLevelAttempt(nodeRunRows, node.ID); ok && !configOnlyActive {
			profile = workflowFrozenNodeProfile(profile, latest)
		}
		if err := validateWorkflowNodeModel(profile, "", node.ID); err != nil {
			return err
		}
	}
	// 完成契约是 Run 创建时快照下来的核对标准。跑到一半改它，等于把「做完
	// 的标准」挪到已经发生的事实之后 —— 之前判过的证据全部作废。要换标准就
	// 开新一轮 Run。
	if completionContractHash(run.Graph.Completion) != completionContractHash(graph.Completion) {
		return errors.New("完成契约不能在中途修改：请开新一轮 Run")
	}
	frozen, err := s.workflowRunFrozenNodes(ctx, run)
	if err != nil {
		return err
	}
	// 未完成节点（可重试、等待用户、跳过）与条件节点可编辑并可移除；编辑后
	// 由服务层开新 attempt 或由 driver 重算条件分支。运行中的 Agent 节点仅
	// 允许 agent/model 配置更新，结构性改动与出边修改仍要求先安全停止。
	editable := map[string]bool{}
	configEditable := map[string]bool{}
	for _, node := range run.Graph.Nodes {
		if node.Kind == NodeKindCondition {
			editable[node.ID] = true
			continue
		}
		if row, ok := latestByNode[node.ID]; ok && runflowEditReattemptable(row.Status) {
			editable[node.ID] = true
			continue
		}
		if runflowNodeActive(run.NodeStates[node.ID]) || runflowNodeActive(latestByNode[node.ID].Status) {
			if node.Kind == NodeKindAgent {
				configEditable[node.ID] = true
			}
		}
	}
	for id := range frozen {
		old, ok := run.Graph.node(id)
		if !ok {
			continue
		}
		nw, ok := graph.node(id)
		if !ok {
			if editable[id] {
				continue
			}
			return fmt.Errorf("%w: %s", ErrFrozenNodeEdit, id)
		}
		if editable[id] {
			continue
		}
		if configEditable[id] && configOnlyChangeFields(old, nw) {
			continue
		}
		ob, _ := json.Marshal(old)
		nb, _ := json.Marshal(nw)
		if string(ob) != string(nb) {
			return fmt.Errorf("%w: %s", ErrFrozenNodeEdit, id)
		}
	}
	// Edges incident to a triggered node are frozen too, including a route
	// change on an existing edge. Plan Task 6 Step 4 is deliberately stricter
	// than "add only unconsumed frontier edges": v1 cannot prove a newly added
	// outgoing edge was not already reasoned about by the node that ran, so it
	// fails closed. Unchanged incident edges and untriggered-subtree edits stay
	// allowed, and this rule can be relaxed later without invalidating history.
	// 可重试节点会重开一轮，它的出边随之解冻（下游要能跟着继续）。
	edgeFrozen := make(map[string]bool, len(frozen))
	for id := range frozen {
		if !editable[id] {
			edgeFrozen[id] = true
		}
	}
	if err := checkWorkflowFrozenEdges(run.Graph.Edges, graph.Edges, edgeFrozen); err != nil {
		return err
	}
	oldGraph := run.Graph
	run.Graph = cloneGraph(graph)
	runflowApplyEditResets(run, oldGraph, graph, nodeRunRows)
	return s.saveEditedRun(ctx, run, oldGraph, nodeRunRows, busy)
}

type workflowEdgeKey struct {
	From  string
	To    string
	Route string
}

// checkWorkflowFrozenEdges compares edge multisets and rejects any change that
// touches a frozen node. An "executed edge" is exactly the (from,to,route)
// tuple; changing the route of an existing incident edge is a semantic edit and
// is therefore frozen as well.
func checkWorkflowFrozenEdges(oldEdges, newEdges []WorkflowEdge, frozen map[string]bool) error {
	count := func(edges []WorkflowEdge) map[workflowEdgeKey]int {
		out := make(map[workflowEdgeKey]int, len(edges))
		for _, e := range edges {
			out[workflowEdgeKey{From: e.From, To: e.To, Route: e.Route}]++
		}
		return out
	}
	oldCount, newCount := count(oldEdges), count(newEdges)
	check := func(changed []workflowEdgeKey) error {
		for _, e := range changed {
			if frozen[e.From] || frozen[e.To] {
				return fmt.Errorf("%w: edge %s->%s", ErrFrozenNodeEdit, e.From, e.To)
			}
		}
		return nil
	}
	var removed, added []workflowEdgeKey
	for k, n := range oldCount {
		if newCount[k] < n {
			removed = append(removed, k)
		}
	}
	for k, n := range newCount {
		if oldCount[k] < n {
			added = append(added, k)
		}
	}
	if err := check(removed); err != nil {
		return err
	}
	return check(added)
}
