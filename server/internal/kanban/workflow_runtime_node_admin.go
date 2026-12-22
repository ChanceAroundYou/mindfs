package kanban

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
)

// W2 T2：节点级管理的服务侧实现（Router 的两个写动作）。
//
// 共同前置：任务未终态、本轮 Run 存在、节点是图里的顶层 agent 节点。
// 「运行中不切换」在这里再判一次 —— 工具层用的是当轮卡片，卡片到 apply 之间
// 节点可能已经跑起来了，所以以**行**为准（唯一节点行还在 queued/running）。

// SetWorkflowNodeModelForRouter 把节点模型档写进本轮 Run 的图（params.model），
// 下一次执行生效。失败 / 未跑过的节点允许改；运行中拒绝；已收尾的节点也
// 允许改 —— 改档本身不触发重跑，要重跑得再发 retry_node，或开新一轮。
func (s *Service) SetWorkflowNodeModelForRouter(ctx context.Context, rootID, taskID, nodeID, model, reason string) error {
	if s == nil {
		return errors.New("kanban service not configured")
	}
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if isTerminalStatus(task.Status) {
		return fmt.Errorf("%w: task is %s", ErrRunflowNodeNotActionable, task.Status)
	}
	nodeID, model = strings.TrimSpace(nodeID), strings.TrimSpace(model)
	if nodeID == "" || model == "" {
		return errors.New("node id and model required")
	}
	if len(model) > 64 {
		return fmt.Errorf("model name too long (max 64 bytes)")
	}
	run, found, err := s.runflowForTask(ctx, store, task.ID)
	if err != nil {
		return err
	}
	if !found || run == nil {
		return fmt.Errorf("%w: task has no workflow run", ErrRunflowNodeNotActionable)
	}
	node, err := requireAgentNode(run, nodeID)
	if err != nil {
		return err
	}
	rows, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return err
	}
	if latest, ok := latestTopLevelRow(rows, nodeID); ok && strings.TrimSpace(latest.CapabilityBasis) != "" {
		profile := workflowFrozenNodeProfile(run.Graph.AgentProfileFor(node), latest)
		profile.Model = model
		if err := validateWorkflowNodeModel(profile, "", nodeID); err != nil {
			return fmt.Errorf("%w: %v", ErrRunflowNodeNotActionable, err)
		}
	} else {
		profile := run.Graph.AgentProfileFor(node)
		profile.Model = model
		if err := validateWorkflowNodeModel(profile, "", nodeID); err != nil {
			return fmt.Errorf("%w: %v", ErrRunflowNodeNotActionable, err)
		}
	}
	for attempt := 0; attempt < 5; attempt++ {
		setGraphNodeParam(&run.Graph, nodeID, "model", model)
		if err := store.SaveRunflow(ctx, run); err != nil {
			if !errors.Is(err, ErrRunConflict) {
				return err
			}
			fresh, loadErr := store.RunflowByID(ctx, run.ID)
			if loadErr != nil {
				return loadErr
			}
			run = fresh
			continue
		}
		log.Printf("[kanban/router] node model set task=%s run=%s node=%s model=%s reason=%q", task.ID, run.ID, nodeID, model, reason)
		return nil
	}
	return ErrRunConflict
}

// SetWorkflowNodeSessionForRouter 把一个已存在且属于同 task/root 的会话绑到
// 未成功收尾节点的 RunflowNode 行上（G-ZM P1.3，#78 恢复）。只改那一行的
// session_key：不改 MainSessionKey、不改节点投影、不自动 resume —— 要不要续跑
// 由 Router 再发 retry_node / resume_run 决定。会话必须在任务关联会话集内，
// 绝不凭字符串信任落库；成功收尾的节点拒绝重绑。
func (s *Service) SetWorkflowNodeSessionForRouter(ctx context.Context, rootID, taskID, nodeID, sessionKey, reason string) error {
	if s == nil {
		return errors.New("kanban service not configured")
	}
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if isTerminalStatus(task.Status) {
		return fmt.Errorf("%w: task is %s", ErrRunflowNodeNotActionable, task.Status)
	}
	nodeID, sessionKey = strings.TrimSpace(nodeID), strings.TrimSpace(sessionKey)
	if nodeID == "" || sessionKey == "" {
		return errors.New("node id and session key required")
	}
	run, found, err := s.runflowForTask(ctx, store, task.ID)
	if err != nil {
		return err
	}
	if !found || run == nil {
		return fmt.Errorf("%w: task has no workflow run", ErrRunflowNodeNotActionable)
	}
	if _, err := requireAgentNode(run, nodeID); err != nil {
		return err
	}
	related, err := store.TaskRelatedSessionKeys(ctx, task.ID)
	if err != nil {
		return err
	}
	allowed := false
	for _, key := range related {
		if key == sessionKey {
			allowed = true
			break
		}
	}
	if !allowed {
		return fmt.Errorf("%w: session %s does not belong to this task", ErrRunflowNodeNotActionable, sessionKey)
	}
	rows, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return err
	}
	var latest *RunflowNode
	for i := range rows {
		if rows[i].NodeID != nodeID {
			continue
		}
		if latest == nil {
			latest = &rows[i]
		}
	}
	if latest == nil {
		return fmt.Errorf("%w: node %s has no run row to bind", ErrRunflowNodeNotActionable, nodeID)
	}
	if latest.Status == RunflowNodeSuccess || latest.Status == RunflowNodeSkipped {
		return fmt.Errorf("%w: 节点 %s 已成功收尾，不能重绑会话", ErrRunflowNodeNotActionable, nodeID)
	}
	if runflowNodeInFlight(rows, nodeID) {
		return fmt.Errorf("%w: 节点 %s 正在运行，运行中不切换", ErrRunflowNodeNotActionable, nodeID)
	}
	if err := store.RebindWorkflowNodeSession(ctx, *latest, sessionKey); err != nil {
		return err
	}
	log.Printf("[kanban/router] node session bound task=%s run=%s node=%s session=%s reason=%q", task.ID, run.ID, nodeID, sessionKey, reason)
	return nil
}

// PatchRunflowForRouter 直接把 Router 的 typed patch 落到当前 Run 快照。
// 历史节点由存储层冻结检查负责；revision 冲突时用补丁后置条件判定是否为
// 「写成功了但游标没推进」的重放，避免同一条决策被改成冲突或重复改图。
func (s *Service) PatchRunflowForRouter(ctx context.Context, rootID, taskID, runID string, baseRevision int, patch WorkflowPatch, reason string) error {
	if s == nil {
		return errors.New("kanban service not configured")
	}
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if isTerminalStatus(task.Status) {
		return fmt.Errorf("%w: task is %s", ErrRunflowNodeNotActionable, task.Status)
	}
	run, found, err := s.runflowForTask(ctx, store, task.ID)
	if err != nil {
		return err
	}
	if !found || run == nil {
		return fmt.Errorf("%w: task has no workflow run", ErrRunflowNodeNotActionable)
	}
	if strings.TrimSpace(runID) == "" || run.ID != strings.TrimSpace(runID) {
		return fmt.Errorf("%w: run %s is not the current run", ErrRunflowNodeNotActionable, runID)
	}
	if err := validateRouterPatchNodeProfiles(run.Graph, patch); err != nil {
		return err
	}
	_, _, err = store.applyRunflowPatch(ctx, task.ID, run.ID, baseRevision, patch, s.sessionRunning)
	if err != nil {
		if errors.Is(err, ErrRunConflict) {
			fresh, loadErr := store.RunflowByID(ctx, run.ID)
			if loadErr == nil && WorkflowPatchSatisfied(fresh.Graph, patch) {
				log.Printf("[kanban/router] patch replay already satisfied task=%s run=%s reason=%q", task.ID, run.ID, reason)
				return nil
			}
		}
		return err
	}
	log.Printf("[kanban/router] run patched task=%s run=%s ops=%d reason=%q", task.ID, run.ID, len(patch.Operations), reason)
	if err := s.WakeRunflow(ctx, rootID, task.ID, "router_edit_runflow"); err != nil {
		return err
	}
	return nil
}

// SkipWorkflowNodeForRouter 跳过一个还没跑过的节点：写一行 skipped、投影同步
// 收尾，然后唤醒 driver 让下游继续（与条件节点未选中时的跳过语义一致）。
func (s *Service) SkipWorkflowNodeForRouter(ctx context.Context, rootID, taskID, nodeID, reason string) error {
	if s == nil {
		return errors.New("kanban service not configured")
	}
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if isTerminalStatus(task.Status) {
		return fmt.Errorf("%w: task is %s", ErrRunflowNodeNotActionable, task.Status)
	}
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return errors.New("node id required")
	}
	run, found, err := s.runflowForTask(ctx, store, task.ID)
	if err != nil {
		return err
	}
	if !found || run == nil {
		return fmt.Errorf("%w: task has no workflow run", ErrRunflowNodeNotActionable)
	}
	node, err := requireAgentNode(run, nodeID)
	if err != nil {
		return err
	}
	rows, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return err
	}
	if runflowNodeInFlight(rows, nodeID) {
		return fmt.Errorf("%w: 节点 %s 正在运行，运行中不切换", ErrRunflowNodeNotActionable, nodeID)
	}
	if runflowNodeStarted(rows, nodeID) {
		return fmt.Errorf("%w: 节点 %s 已经跑过，跳过只用于还没开始执行的节点", ErrRunflowNodeNotActionable, nodeID)
	}
	if state := strings.TrimSpace(run.NodeStates[nodeID]); state != "" && state != RunflowNodePending {
		return fmt.Errorf("%w: 节点 %s 已经是 %s", ErrRunflowNodeNotActionable, nodeID, state)
	}
	if _, err := s.commitSkippedWorkflowNode(ctx, store, run, node, reason); err != nil {
		return err
	}
	if err := s.WakeRunflow(ctx, rootID, task.ID, "router_skip_node"); err != nil {
		// 投影已经写好了：唤醒失败只是这一拍没跑，下一次唤醒/启动对账会把下游捡起来。
		log.Printf("[kanban/router] skip node wake failed task=%s node=%s err=%v", task.ID, nodeID, err)
	}
	return nil
}

// requireAgentNode 解析顶层 agent 节点（Loop 内部节点不接受节点级管理）。
func requireAgentNode(run *Runflow, nodeID string) (WorkflowNode, error) {
	for _, node := range run.Graph.Nodes {
		if node.ID != nodeID {
			continue
		}
		if node.Kind != NodeKindAgent {
			return WorkflowNode{}, fmt.Errorf("%w: 节点 %s 是 %s，节点级管理只支持 agent 节点", ErrRunflowNodeNotActionable, nodeID, node.Kind)
		}
		return node, nil
	}
	return WorkflowNode{}, fmt.Errorf("%w: unknown node %q", ErrRunflowNodeNotActionable, nodeID)
}

// setGraphNodeParam 改图里某个节点的参数（写时复制，避免与其它 Run 共享 map）。
func setGraphNodeParam(graph *WorkflowDefinition, nodeID, key, value string) {
	for i := range graph.Nodes {
		if graph.Nodes[i].ID != nodeID {
			continue
		}
		params := make(map[string]any, len(graph.Nodes[i].Params)+1)
		for k, v := range graph.Nodes[i].Params {
			params[k] = v
		}
		params[key] = value
		graph.Nodes[i].Params = params
		return
	}
}

// runflowNodeInFlight 报告某节点的唯一行是否还在跑（运行中不切换的唯一依据）。
// 普通 pending（还没跑）也算在飞；停在等待/待核实的行由各自动词处理。
func runflowNodeInFlight(rows []RunflowNode, nodeID string) bool {
	latest, ok := latestTopLevelRow(rows, nodeID)
	return ok && (latest.Status == RunflowNodeRunning || (latest.Status == RunflowNodePending && latest.PendingReason == ""))
}

// runflowNodeStarted 报告某节点是否已经跑过（跳过只用于真正没跑过的节点）。
func runflowNodeStarted(rows []RunflowNode, nodeID string) bool {
	_, ok := latestTopLevelRow(rows, nodeID)
	return ok
}

// latestTopLevelRow 取该节点的顶层行；唯一节点模型下一个节点一行，先到先得。
func latestTopLevelRow(rows []RunflowNode, nodeID string) (RunflowNode, bool) {
	var latest RunflowNode
	found := false
	for _, row := range rows {
		if row.NodeID != nodeID || row.LoopPath != "" {
			continue
		}
		if !found {
			latest, found = row, true
		}
	}
	return latest, found
}
