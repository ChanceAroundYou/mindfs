package kanban

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
)

func (s *Service) advanceWorkflowLoop(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode) (bool, error) {
	if run.LoopState == nil {
		run.LoopState = map[string]*LoopState{}
	}
	if run.NodeStates == nil {
		run.NodeStates = map[string]string{}
	}
	if run.NodeOutputs == nil {
		run.NodeOutputs = map[string]map[string]any{}
	}
	cfg, err := parseWorkflowLoopConfig(node)
	if err != nil {
		// An unparseable loop (legacy/hand-edited snapshot) must stop visibly,
		// not silently succeed or spin.
		return false, s.stopWorkflowLoop(ctx, store, run, node, RunflowNodePending,
			map[string]any{"error": err.Error()}, WorkflowEventLoopLimit)
	}
	ls := run.LoopState[node.ID]
	if ls == nil || ls.Iteration <= 0 {
		fresh := &LoopState{Iteration: 1, MaxIterations: cfg.MaxIterations}
		run.LoopState[node.ID] = fresh
		run.NodeStates[node.ID] = RunflowNodeRunning
		if err := s.saveWorkflowLoopProjection(ctx, store, run, node, WorkflowEventLoopIteration,
			map[string]any{"iteration": 1}); err != nil {
			return false, err
		}
		return true, s.projectWorkflowTaskStatus(ctx, store, run)
	}
	if ls.Iteration > cfg.MaxIterations {
		return false, s.stopWorkflowLoop(ctx, store, run, node, RunflowNodePending,
			map[string]any{"iterations": ls.Iteration, "reason": "loop iteration exceeds max_iterations"},
			WorkflowEventLoopLimit)
	}
	ls.MaxIterations = cfg.MaxIterations

	runs, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return false, err
	}
	sub := workflowLoopIterationRun(cfg.Inner, runs, node.ID, ls.Iteration)
	ready, skipped, err := EngineReadyNodes(sub)
	if err != nil {
		return false, err
	}
	if len(skipped) > 0 {
		inner, ok := cfg.Inner.node(skipped[0])
		if !ok {
			return false, fmt.Errorf("loop %q: engine returned unknown skipped node %q", node.ID, skipped[0])
		}
		if _, _, err := store.CommitWorkflowNodeTransition(ctx, run, WorkflowNodeTransition{
			RunflowNode: workflowLoopRunflowNode(run, node, inner, ls.Iteration, RunflowNodeSkipped),
			EventType:   WorkflowEventNodeSkipped,
		}); err != nil {
			return false, err
		}
		return true, nil
	}
	if len(ready) > 0 {
		inner, ok := cfg.Inner.node(ready[0])
		if !ok {
			return false, fmt.Errorf("loop %q: engine returned unknown ready node %q", node.ID, ready[0])
		}
		switch inner.Kind {
		case NodeKindAgent:
			nr := workflowLoopRunflowNode(run, node, inner, ls.Iteration, RunflowNodePending)
			finished, runErr := s.RunWorkflowNodeAttempt(ctx, store, run, inner, nr)
			if runErr != nil {
				// 满额排队：干净停住，补位拍重新放行；节点行保持 pending。
				if errors.Is(runErr, ErrProjectExecLimitReached) {
					return false, nil
				}
				// The attempt is already persisted as a terminal failure; the next
				// step maps it onto the loop projection. Only a non-persisted
				// error (e.g. DB failure) is returned as fatal.
				if finished.Status == RunflowNodeFail || (finished.Status == RunflowNodePending && workflowNodeParked(finished.Output)) {
					return true, nil
				}
				return false, runErr
			}
			return true, nil
		case NodeKindCondition:
			return s.advanceWorkflowLoopCondition(ctx, store, run, node, inner, ls.Iteration, sub)
		case NodeKindNotify:
			return s.advanceWorkflowLoopNotify(ctx, store, run, node, inner, ls.Iteration)
		default:
			return false, s.stopWorkflowLoop(ctx, store, run, node, RunflowNodePending,
				map[string]any{"iterations": ls.Iteration, "reason": "unsupported inner node kind " + inner.Kind},
				WorkflowEventLoopLimit)
		}
	}
	if !workflowLoopIterationTerminal(cfg.Inner, sub) {
		// No ready node yet every inner node is not terminal: the driver is
		// waiting on an inner node that is still running (restart window).
		// Stop here; startup reconciliation decides whether it may resume.
		return false, s.projectWorkflowTaskStatus(ctx, store, run)
	}
	return s.finishWorkflowLoopIteration(ctx, store, run, node, cfg, ls, sub)
}

func (s *Service) advanceWorkflowLoopCondition(ctx context.Context, store *TaskStore, run *Runflow, loop, inner WorkflowNode, iteration int, sub *Runflow) (bool, error) {
	root := workflowExpressionRoot(run.NodeOutputs, sub.NodeOutputs)
	route, err := evaluateWorkflowConditionRoot(root, inner)
	if err != nil {
		// Invalid expressions are graph failures, not questions for the user.
		nr := workflowLoopRunflowNode(run, loop, inner, iteration, RunflowNodeFail)
		nr.Output = map[string]any{"error": err.Error()}
		if _, _, cerr := store.CommitWorkflowNodeTransition(ctx, run, WorkflowNodeTransition{
			RunflowNode: nr, EventType: WorkflowEventNodeFailed,
			EventPayload: map[string]any{"error": err.Error()},
		}); cerr != nil {
			return false, cerr
		}
		return false, s.stopWorkflowLoop(ctx, store, run, loop, RunflowNodeFail,
			workflowLoopOutput(iteration, sub.NodeOutputs, err.Error()), WorkflowEventNodeFailed)
	}
	nr := workflowLoopRunflowNode(run, loop, inner, iteration, RunflowNodeSuccess)
	// The selected route lives on the RunflowNode output so recovery can rebuild the
	// iteration's skip/join state without a run-level field.
	nr.Output = map[string]any{"route": route}
	if _, _, err := store.CommitWorkflowNodeTransition(ctx, run, WorkflowNodeTransition{
		RunflowNode: nr, EventType: WorkflowEventNodeSucceeded, Route: route,
	}); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) advanceWorkflowLoopNotify(ctx context.Context, store *TaskStore, run *Runflow, loop, inner WorkflowNode, iteration int) (bool, error) {
	message, _ := inner.Params["message"].(string)
	message = strings.TrimSpace(message)
	if message == "" {
		message = inner.Name
	}
	if message == "" {
		message = inner.ID
	}
	nr := workflowLoopRunflowNode(run, loop, inner, iteration, RunflowNodeSuccess)
	nr.Output = map[string]any{"message": message}
	if _, _, err := store.CommitWorkflowNodeTransition(ctx, run, WorkflowNodeTransition{
		RunflowNode: nr, EventType: WorkflowEventNodeNotified,
		EventPayload: map[string]any{"message": message},
	}); err != nil {
		return false, err
	}
	return true, nil
}

// finishWorkflowLoopIteration evaluates the exit expression only after every
// inner node is terminal. Missing/invalid fields and a bound hit both stop as
// pending（输出带 park 标记，等待用户或核实）; only an explicit exit succeeds.
func (s *Service) finishWorkflowLoopIteration(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, cfg workflowLoopConfig, ls *LoopState, sub *Runflow) (bool, error) {
	for _, inner := range cfg.Inner.Nodes {
		switch sub.NodeStates[inner.ID] {
		case RunflowNodeFail, RunflowNodeCancelled:
			return false, s.stopWorkflowLoop(ctx, store, run, node, RunflowNodeFail,
				workflowLoopOutput(ls.Iteration, sub.NodeOutputs, "inner node "+inner.ID+" failed"),
				WorkflowEventNodeFailed)
		case RunflowNodePending:
			if workflowNodeParked(sub.NodeOutputs[inner.ID]) {
				return false, s.stopWorkflowLoop(ctx, store, run, node, RunflowNodePending,
					workflowLoopOutput(ls.Iteration, sub.NodeOutputs, "inner node "+inner.ID+" needs attention"),
					WorkflowEventNodeBlocked)
			}
		}
	}
	root := workflowExpressionRoot(run.NodeOutputs, sub.NodeOutputs)
	exit, err := EvalSafeExpression(cfg.ExitExpression, root)
	if err != nil {
		return false, s.stopWorkflowLoop(ctx, store, run, node, RunflowNodeFail,
			workflowLoopOutput(ls.Iteration, sub.NodeOutputs, err.Error()), WorkflowEventNodeFailed)
	}
	if exit {
		run.LoopState[node.ID] = ls
		run.NodeStates[node.ID] = RunflowNodeSuccess
		run.NodeOutputs[node.ID] = workflowLoopOutput(ls.Iteration, sub.NodeOutputs, "")
		if err := s.saveWorkflowLoopProjection(ctx, store, run, node, WorkflowEventLoopExited,
			map[string]any{"iteration": ls.Iteration}); err != nil {
			return false, err
		}
		// Downstream nodes may be ready now; keep the driver running.
		return true, nil
	}
	if ls.Iteration >= cfg.MaxIterations {
		run.LoopState[node.ID] = ls
		run.NodeStates[node.ID] = RunflowNodePending
		run.NodeOutputs[node.ID] = parkRunflowOutput(workflowLoopOutput(ls.Iteration, sub.NodeOutputs, "loop reached max_iterations"), "loop_limit_reached")
		if err := s.saveWorkflowLoopProjection(ctx, store, run, node, WorkflowEventLoopLimit,
			map[string]any{"iteration": ls.Iteration}); err != nil {
			return false, err
		}
		return false, s.projectWorkflowTaskStatus(ctx, store, run)
	}
	ls.Iteration++
	run.LoopState[node.ID] = ls
	run.NodeStates[node.ID] = RunflowNodeRunning
	if err := s.saveWorkflowLoopProjection(ctx, store, run, node, WorkflowEventLoopIteration,
		map[string]any{"iteration": ls.Iteration}); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) stopWorkflowLoop(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, status string, output map[string]any, eventType string) error {
	run.NodeStates[node.ID] = status
	if run.NodeOutputs == nil {
		run.NodeOutputs = map[string]map[string]any{}
	}
	if status == RunflowNodePending {
		reason, _ := output["error"].(string)
		if reason == "" {
			reason, _ = output["reason"].(string)
		}
		output = parkRunflowOutput(output, reason)
	}
	run.NodeOutputs[node.ID] = output
	if err := s.saveWorkflowLoopProjection(ctx, store, run, node, eventType,
		map[string]any{"status": status}); err != nil {
		return err
	}
	return s.projectWorkflowTaskStatus(ctx, store, run)
}

// saveWorkflowLoopProjection persists LoopState/NodeStates plus its typed event.
// A concurrent writer winning the revision race is not a failure: this driver
// reloads the authoritative run on its next step, so the transition is simply
// recomputed from the persisted iteration number.
func (s *Service) saveWorkflowLoopProjection(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, eventType string, payload map[string]any) error {
	err := store.SaveRunflowWithEvent(ctx, run, RunflowEvent{
		Type: eventType, NodeID: node.ID, Payload: payload,
	})
	if errors.Is(err, ErrRunConflict) {
		return nil
	}
	return err
}

func workflowLoopRunflowNode(run *Runflow, loop, inner WorkflowNode, iteration int, status string) RunflowNode {
	return RunflowNode{
		ID:        runflowNodeID(run.ID, inner.ID, loop.ID, iteration),
		RunID:     run.ID,
		NodeID:    inner.ID,
		LoopPath:  loop.ID,
		Iteration: iteration,
		Status:    status,
	}
}

func workflowLoopOutput(iteration int, outputs map[string]map[string]any, reason string) map[string]any {
	inner := make(map[string]any, len(outputs))
	for id, output := range outputs {
		inner[id] = output
	}
	out := map[string]any{"iterations": iteration, "outputs": inner}
	if reason != "" {
		out["reason"] = reason
	}
	return out
}

func (s *Service) projectWorkflowTaskStatus(ctx context.Context, store *TaskStore, run *Runflow) error {
	// 已结算的任务头是操作员的决定，不是派生量：节点收尾可能晚于结算落地，
	// 把投影盖上去会让结算看起来被忽略，也可能在下一次唤醒重拉 claim。
	currentStatus := ""
	if task, err := store.GetTask(ctx, run.TaskID); err == nil {
		if isTerminalStatus(task.Status) {
			return nil
		}
		currentStatus = task.Status
	}
	status := taskStatusFromRun(run)
	// Run 级结算（成功/失败/取消）说明这一轮已经收尾：taskStatusFromRun 已把任务头
	// 交回 pending（等任务级验收），此时不能再按「还在跑」把任务扣在 running ——
	// 否则节点全部终态后任务头会永远挂在「执行中」。下面两条防闪守卫只服务
	// 「投影暂时给 pending 但这一轮还没收尾」的窗口。
	settled := runProjectionSettled(run)
	// 回合已由 executeRunflow 标记为 running；此刻可能还没有节点真正开跑
	// （Router 决策/排队）。投影得到 pending 时不能把运行中的任务降级，
	// 否则界面会在「执行中」和「待开始」之间闪。
	if status == StatusPending && currentStatus == StatusRunning && !settled && !hasSuspendedNode(run) {
		status = StatusRunning
	}
	// 投影只看节点行/状态，看不到「会话还在回话」：节点刚收尾、finalize 还没走完，
	// 或同一任务另一条节点会话仍在跑时，投影会先给出 pending。此刻按活会话
	// 再判一次，有人还在跑就保持 running，避免任务头在待处理/执行中之间闪。
	if status == StatusPending && !settled && s.taskRuntimeLive(ctx, store, run.TaskID, "") {
		status = StatusRunning
	}
	if err := store.UpdateTaskStatus(ctx, run.TaskID, status, isTerminalStatus(status)); err != nil {
		// 并发闸满额：投影不强行抬状态，任务保持排队（queued），释放后补位放行。
		if errors.Is(err, ErrProjectExecLimitReached) {
			return nil
		}
		return err
	}
	// 任务投影是这一轮唯一可信的终态来源：把结果结算回 Router 的回复。
	// 运行中（status=running）settle 是 no-op。
	s.settleWorkflowReply(ctx, store, run)
	// 审批附言（若有）排在这一轮之后：成功收尾才交给下一轮。
	s.dispatchQueuedGateNote(ctx, store, run)
	// 一轮全部成功 = 任务树上的活做完了：把它并回主 checkout 的当前分支
	// （w2 → w1 → main 的最后一段）。失败/取消不合；冲突留下现场并转 needs-user。
	// 合并不了不能把已经成功的一轮说成失败，所以只记日志。
	if ProjectStatusFromRun(run) == StatusSuccess {
		if err := s.autoMergeTaskWorktreeAfterRun(ctx, store, run); err != nil {
			log.Printf("[kanban/worktree] task.merge.after_run task=%s run=%s err=%v", run.TaskID, run.ID, err)
		}
	}
	if detail, err := store.GetDetail(ctx, run.TaskID); err == nil && s != nil && s.Runner != nil {
		s.Runner.TaskUpdated(detail.Task.RootID, detail)
	}
	return nil
}

// workflowTopLevelNode builds the top-level node row identity. Loop packages
// will supply loop_path/iteration through their own keys.
func workflowTopLevelNode(run *Runflow, node WorkflowNode) RunflowNode {
	return RunflowNode{
		ID:      runflowNodeID(run.ID, node.ID, "", 0),
		RunID:   run.ID,
		NodeID:  node.ID,
		Status:  RunflowNodePending,
	}
}

func runflowNodeID(runID, nodeID, loopPath string, iteration int) string {
	return fmt.Sprintf("%s:%s:%s:%d", runID, nodeID, loopPath, iteration)
}

// EvaluateWorkflowCondition implements the D6-confirmed expression root:
// every executed node contributes `{<node_id>: {output: <persisted output>}}`,
// so expressions read fully qualified paths such as `build.output.files > 0`.
// A missing node/field is an error (never silently false).
func EvaluateWorkflowCondition(run *Runflow, node WorkflowNode) (string, error) {
	return evaluateWorkflowConditionRoot(workflowExpressionRoot(run.NodeOutputs, nil), node)
}

// evaluateWorkflowConditionRoot is the shared D6 evaluator: the caller decides
// which outputs are in scope (top-level run, or run + current loop iteration).
func evaluateWorkflowConditionRoot(root map[string]any, node WorkflowNode) (string, error) {
	expr, _ := node.Params["expression"].(string)
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return "", fmt.Errorf("condition node %q: expression required", node.ID)
	}
	routes, err := workflowConditionRoutes(node)
	if err != nil {
		return "", err
	}
	ok, err := EvalSafeExpression(expr, root)
	if err != nil {
		return "", err
	}
	route := WorkflowRouteFail
	if ok {
		route = WorkflowRoutePass
	}
	for _, r := range routes {
		if r == route {
			return route, nil
		}
	}
	return "", fmt.Errorf("condition node %q: route %q not declared", node.ID, route)
}

func workflowConditionRoutes(node WorkflowNode) ([]string, error) {
	raw, _ := node.Params["routes"].([]any)
	var routes []string
	for _, r := range raw {
		if s, ok := r.(string); ok && strings.TrimSpace(s) != "" {
			routes = append(routes, s)
		}
	}
	// JSON round-trips may also produce []string (e.g. Go-built fixtures).
	if len(routes) == 0 {
		if ss, ok := node.Params["routes"].([]string); ok {
			routes = append(routes, ss...)
		}
	}
	if len(routes) == 0 {
		return nil, fmt.Errorf("condition node %q: routes required", node.ID)
	}
	return routes, nil
}
