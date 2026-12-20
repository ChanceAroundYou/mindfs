package kanban

import (
	"encoding/json"
	"fmt"
	"strings"
)

// workflowLoopConfig is the persisted contract of one Loop node. Parsing is
// strict: a missing bound, exit expression or inner graph is an error, never a
// silent default (the spec makes all three mandatory).
type workflowLoopConfig struct {
	MaxIterations  int
	ExitExpression string
	Inner          WorkflowDefinition
}

func workflowLoopGraph(n WorkflowNode) (WorkflowDefinition, error) {
	raw, ok := n.Params["graph"]
	if !ok || raw == nil {
		return WorkflowDefinition{}, fmt.Errorf("loop node %q: inner graph required", n.ID)
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return WorkflowDefinition{}, err
	}
	var inner WorkflowDefinition
	if err := json.Unmarshal(b, &inner); err != nil {
		return WorkflowDefinition{}, fmt.Errorf("loop node %q: invalid inner graph: %w", n.ID, err)
	}
	if len(inner.Nodes) == 0 {
		return WorkflowDefinition{}, fmt.Errorf("loop node %q: inner graph must have at least one node", n.ID)
	}
	return inner, nil
}

func parseWorkflowLoopConfig(n WorkflowNode) (workflowLoopConfig, error) {
	max, ok := toInt(n.Params["max_iterations"])
	if !ok {
		return workflowLoopConfig{}, fmt.Errorf("loop node %q: max_iterations required (1..20)", n.ID)
	}
	if max < LoopMinMax || max > LoopMaxMax {
		return workflowLoopConfig{}, fmt.Errorf("loop node %q: max_iterations must be %d..%d", n.ID, LoopMinMax, LoopMaxMax)
	}
	exit, _ := n.Params["exit_expression"].(string)
	exit = strings.TrimSpace(exit)
	if exit == "" {
		return workflowLoopConfig{}, fmt.Errorf("loop node %q: exit_expression required", n.ID)
	}
	inner, err := workflowLoopGraph(n)
	if err != nil {
		return workflowLoopConfig{}, err
	}
	return workflowLoopConfig{MaxIterations: max, ExitExpression: exit, Inner: inner}, nil
}

// workflowLoopIterationRun projects one iteration's persisted RunflowNodes into the
// engine's sub-run view. The run's own NodeStates/NodeOutputs never carry inner
// nodes: they are per-iteration facts, and older iterations must stay in the
// RunflowNode history rather than be overwritten by the next pass.
func workflowLoopIterationRun(inner WorkflowDefinition, runs []RunflowNode, loopID string, iteration int) *Runflow {
	sub := &Runflow{
		ID:             loopID,
		Graph:          inner,
		NodeStates:     map[string]string{},
		NodeOutputs:    map[string]map[string]any{},
		SelectedRoutes: map[string]string{},
	}
	best := map[string]RunflowNode{}
	for _, nr := range runs {
		if nr.LoopPath != loopID || nr.Iteration != iteration {
			continue
		}
		if cur, seen := best[nr.NodeID]; !seen || nr.Attempt >= cur.Attempt {
			best[nr.NodeID] = nr
		}
	}
	for id, nr := range best {
		state := nr.Status
		if state == RunflowNodeQueued {
			// A requeued inner row is ready to execute again; the persisted row
			// (not a fresh attempt) is what the executor claims.
			state = RunflowNodePending
		}
		sub.NodeStates[id] = state
		if nr.Output != nil {
			sub.NodeOutputs[id] = nr.Output
		}
		// Inner condition routes are per-iteration facts; they live on the
		// condition's RunflowNode output so recovery needs no extra run field.
		if route, ok := nr.Output["route"].(string); ok && strings.TrimSpace(route) != "" {
			sub.SelectedRoutes[id] = route
		}
	}
	return sub
}

// workflowLoopIterationTerminal reports whether every inner node reached a
// terminal state in this iteration. Running nodes are not terminal.
func workflowLoopIterationTerminal(inner WorkflowDefinition, sub *Runflow) bool {
	for _, n := range inner.Nodes {
		switch sub.NodeStates[n.ID] {
		case RunflowNodeSuccess, RunflowNodeSkipped, RunflowNodeFail, RunflowNodeWaitingUser, RunflowNodeUnknown, RunflowNodeCancelled:
		default:
			return false
		}
	}
	return true
}

// workflowExpressionRoot merges the run-level outputs with the current loop
// iteration's inner outputs. D6: expressions always read `node_id.output.*`;
// inner ids are validated to be unique across the whole workflow, so the two
// sets cannot shadow each other.
func workflowExpressionRoot(outer map[string]map[string]any, inner map[string]map[string]any) map[string]any {
	root := make(map[string]any, len(outer)+len(inner))
	for id, output := range outer {
		root[id] = map[string]any{"output": output}
	}
	for id, output := range inner {
		root[id] = map[string]any{"output": output}
	}
	return root
}

// workflowNodeByID resolves a node through loop inner graphs. Inner ids are
// validated unique across the whole definition, so the first match is the only
// match; callers that only need node kind/params (comment routing, activity)
// must use this rather than the top-level-only Graph.node.
func workflowNodeByID(d WorkflowDefinition, id string) (WorkflowNode, bool) {
	for _, n := range d.Nodes {
		if n.ID == id {
			return n, true
		}
		if n.Kind != NodeKindLoop {
			continue
		}
		inner, err := workflowLoopGraph(n)
		if err != nil {
			continue
		}
		if found, ok := workflowNodeByID(inner, id); ok {
			return found, true
		}
	}
	return WorkflowNode{}, false
}

// workflowAgentNodeIDs returns every agent node id, including agents nested in
// loop inner graphs. Used to classify active RunflowNodes for comment binding.
func workflowAgentNodeIDs(d WorkflowDefinition) map[string]bool {
	ids := map[string]bool{}
	for _, n := range d.Nodes {
		switch n.Kind {
		case NodeKindAgent:
			ids[n.ID] = true
		case NodeKindLoop:
			if inner, err := workflowLoopGraph(n); err == nil {
				for id := range workflowAgentNodeIDs(inner) {
					ids[id] = true
				}
			}
		}
	}
	return ids
}

// EngineReadyNodes returns nodes ready to run and nodes to mark skipped.
// A node is ready when all its predecessors are success OR skipped via an
// unselected condition route. A join node only waits for actually-selected
// predecessors; unselected branches are reported as skipped (not blocking).
func EngineReadyNodes(run *Runflow) (ready []string, skipped []string, err error) {
	if run == nil {
		return nil, nil, fmt.Errorf("nil run")
	}
	// Build predecessor list with route info
	type predInfo struct {
		from  string
		route string // empty for unconditional edges
	}
	preds := map[string][]predInfo{}
	// Also collect which nodes are targets of unselected routes => candidates for skip
	unselectedTargets := map[string]bool{}
	for _, e := range run.Graph.Edges {
		preds[e.To] = append(preds[e.To], predInfo{from: e.From, route: e.Route})
		from, _ := run.Graph.node(e.From)
		if from.Kind == NodeKindCondition && run.SelectedRoutes[e.From] != "" {
			if e.Route != run.SelectedRoutes[e.From] {
				unselectedTargets[e.To] = true
			}
		}
	}
	// Fixpoint skip propagation: a pending node whose every incoming edge
	// comes from an unselected condition route (or from an already-skipped
	// node) is skipped. This must run to a fixpoint so joins downstream of
	// a skipped branch are not blocked even though the caller has not yet
	// persisted the intermediate skipped states. Compute skippedSet once,
	// then the per-node loop below only classifies.
	skippedSet := map[string]bool{}
	changed := true
	for changed {
		changed = false
		for _, n := range run.Graph.Nodes {
			if skippedSet[n.ID] || run.NodeStates[n.ID] == RunflowNodeSuccess || run.NodeStates[n.ID] == RunflowNodeSkipped {
				continue
			}
			ps := preds[n.ID]
			if len(ps) == 0 || !unselectedTargets[n.ID] {
				// A node with no condition-unselected incoming edge cannot be
				// skipped unless every pred is already in skippedSet and at
				// least one pred is a skippedSet member through a chain.
				// For join nodes, each pred may individually be unselected via
				// its own ancestors; test per-pred below.
				if len(ps) == 0 {
					continue
				}
				// fall through to per-pred check
			}
			allUnselected := true
			for _, pr := range ps {
				from, _ := run.Graph.node(pr.from)
				sel := run.SelectedRoutes[pr.from]
				if from.Kind == NodeKindCondition && sel != "" && sel != pr.route {
					continue
				}
				if skippedSet[pr.from] {
					continue
				}
				allUnselected = false
				break
			}
			if allUnselected {
				// Must have at least one unselected condition edge in its
				// ancestry; if all preds are merely skippedSet, chain is
				// sufficient (transitive skip).
				skippedSet[n.ID] = true
				changed = true
			}
		}
	}
	// Seed skipped slice in node order from the fixpoint set, excluding
	// already-terminal nodes (engine contract: create one RunflowNode per skip).
	for _, n := range run.Graph.Nodes {
		if skippedSet[n.ID] && (run.NodeStates[n.ID] == "" || run.NodeStates[n.ID] == RunflowNodePending) {
			skipped = append(skipped, n.ID)
		}
	}
	for _, n := range run.Graph.Nodes {
		st := run.NodeStates[n.ID]
		// Pending with a diagnostic outcome needs explicit Router intervention.
		if st == RunflowNodePending && pendingNodeNeedsResume(run.NodeOutputs[n.ID]) {
			continue
		}
		// cancelled/unknown are terminal decisions (D8: never auto-replay an
		// ambiguous side effect); treating them as ready would re-enter the same
		// persisted row and spin the driver to its step limit.
		if st == RunflowNodeSuccess || st == RunflowNodeRunning || st == RunflowNodeQueued || st == RunflowNodeWaitingUser || st == RunflowNodeFail || st == RunflowNodeSkipped || st == RunflowNodeCancelled || st == RunflowNodeUnknown {
			continue
		}
		if skippedSet[n.ID] {
			continue
		}
		ps := preds[n.ID]
		if len(ps) == 0 {
			ready = append(ready, n.ID)
			continue
		}
		// routeSelected reports whether edge p (as an incoming edge to the
		// current node) is on the branch actually chosen at its condition source.
		// Non-condition preds and undecided conditions are not unselected.
		isUnselectedEdge := func(p predInfo) bool {
			from, _ := run.Graph.node(p.from)
			if from.Kind != NodeKindCondition {
				return false
			}
			sel := run.SelectedRoutes[p.from]
			return sel != "" && sel != p.route
		}
		// Ready iff every actually-selected predecessor is success/skipped.
		// Unselected-route predecessors and their (transitively) skipped
		// subtrees never block a join.
		allDone := true
		for _, p := range ps {
			if isUnselectedEdge(p) {
				continue
			}
			// A predecessor whose own state is skipped (unselected branch
			// already materialized) counts as satisfied for joins.
			if run.NodeStates[p.from] == RunflowNodeSkipped || skippedSet[p.from] {
				continue
			}
			// 被取消的节点同样不再产出，但这一轮还要继续：把它当成「已满足」，
			// 否则下游全部永远 ready 不了，整轮挂在一个用户主动砍掉的步骤上
			// （W1 T4 实测：cancel_node 之后驱动空转 1000 步）。
			if run.NodeStates[p.from] == RunflowNodeCancelled {
				continue
			}
			if run.NodeStates[p.from] != RunflowNodeSuccess {
				allDone = false
				break
			}
		}
		if allDone {
			ready = append(ready, n.ID)
		}
	}
	return ready, skipped, nil
}

// EngineEvaluateLoop evaluates the loop exit expression after an iteration.
// Returns RunflowNodeSuccess if exit=true, RunflowNodeRunning to continue another
// iteration, or RunflowNodeWaitingUser when max iterations reached (needs-user).
func EngineEvaluateLoop(run *Runflow, loopID string, outputs map[string]any) (string, error) {
	ls, ok := run.LoopState[loopID]
	if !ok || ls == nil {
		return "", fmt.Errorf("loop %q: no loop state", loopID)
	}
	expr := run.LoopExitExpr[loopID]
	// fall back to node param
	if expr == "" {
		if n, ok := run.Graph.node(loopID); ok {
			expr, _ = n.Params["exit_expression"].(string)
		}
	}
	if expr == "" {
		return RunflowNodeRunning, nil
	}
	exit, err := EvalSafeExpression(expr, outputs)
	if err != nil {
		return "", err
	}
	if exit {
		return RunflowNodeSuccess, nil
	}
	if ls.Iteration >= ls.MaxIterations {
		return RunflowNodeWaitingUser, nil
	}
	return RunflowNodeRunning, nil
}

// ProjectStatusFromRun projects Runflow/RunflowNode states onto the legacy
// Task.Status column (spec §新旧执行模型互斥). Nil run => "" (legacy engine
// keeps driving Status; migrated tasks only are projected).
func ProjectStatusFromRun(run *Runflow) string {
	if run == nil {
		return ""
	}
	hasFailed, hasActive := false, false
	hasWaiting := false
	hasRunning := false
	hasPending := false
	allSuccess := len(run.Graph.Nodes) > 0
	allCancelled := len(run.Graph.Nodes) > 0
	for _, n := range run.Graph.Nodes {
		st := run.NodeStates[n.ID]
		if st != RunflowNodeCancelled {
			allCancelled = false
		}
		switch st {
		case RunflowNodeWaitingUser, RunflowNodeUnknown:
			hasWaiting = true
			allSuccess = false
		case RunflowNodeRunning, RunflowNodeQueued:
			hasActive = hasActive || st == RunflowNodeRunning
			hasRunning = true
			allSuccess = false
		case RunflowNodeSuccess, RunflowNodeSkipped:
		case RunflowNodeFail:
			hasFailed = true
			allSuccess = false
		case RunflowNodeCancelled:
			allSuccess = false
		default:
			hasPending = true
			allSuccess = false
		}
	}
	// 运行中优先于等待：一个节点停在 human_gate / waiting_user 不等于任务停了，
	// 别的分支的节点此刻在跑，任务头就必须是 running。反过来的顺序（等待优先）
	// 会把「节点会话说在跑、任务却显示待处理」变成投影的常态。
	if hasFailed && !hasActive {
		return StatusFail
	}
	if allSuccess {
		return StatusSuccess
	}
	if hasRunning {
		return StatusRunning
	}
	if hasWaiting {
		return StatusWaitingUser
	}
	if allCancelled {
		return StatusCancelled
	}
	if hasPending {
		return StatusPending
	}
	return StatusPending
}

// taskStatusFromRun 把 Run 投影映射成**任务看板**状态。
//
// 一轮跑完（成功或失败）都不等于任务结束：执行结果要交回用户审核，用户可以
// 继续追问，也可以显式点「完成」把它收口。成功轮次待审核，失败轮次回到 pending 等 Router 处理。
//
// 一次失败就是封板是错的（2026-11-19 用户：任务 #91 的 execute 撞 502，一轮就
// 被扔进「已结束 → 取消」，再发留言直接「任务已结束」）。失败信息仍然完整可见
// —— 回复按 Run 投影结算成 failed + 原因，只是任务本身还开着。
// 节点/轮次取消不封板：只有显式停止任务（CancelRunflow）才是终态；这里把
// cancelled 也归回 pending 等用户或 Router 继续处理。Run 侧保留 cancelled 供
// 绑定守卫、Run 历史和回复结算判断「这一轮已结束」。
func taskStatusFromRun(run *Runflow) string {
	status := ProjectStatusFromRun(run)
	if status == StatusFail || status == StatusCancelled {
		return StatusPending
	}
	if status == StatusSuccess {
		return StatusWaitingUser
	}
	return status
}

// runflowEnded reports whether every node in the run graph reached a
// terminal state. ProjectStatusFromRun answers the board-status question (a
// cancelled round leaves the task open); run lifecycle guards need the stricter
// question of whether any node can still advance.
func runflowEnded(run *Runflow) bool {
	if run == nil || len(run.Graph.Nodes) == 0 {
		return false
	}
	for _, n := range run.Graph.Nodes {
		if !workflowNodeStateTerminal(run.NodeStates[n.ID]) {
			return false
		}
	}
	return true
}
