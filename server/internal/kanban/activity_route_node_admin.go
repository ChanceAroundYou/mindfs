package kanban

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// W2 T2 的节点级管理动作如何在决策被应用时落地。
//
// 与取消一样走端口：ActivityService 不认识 kanban.Service，端口由装配期接上。
// 两个动作都不改动任务状态、不结算回复 —— 它们是「把这一轮继续下去」的手段，
// 不是收尾。

// ActivityNodeAdmin 是节点级管理端口（改档 / 跳过 / 绑会话）。
type ActivityNodeAdmin interface {
	SetWorkflowNodeModelForRouter(ctx context.Context, rootID, taskID, nodeID, model, reason string) error
	SetWorkflowNodeSessionForRouter(ctx context.Context, rootID, taskID, nodeID, sessionKey, reason string) error
	SkipWorkflowNodeForRouter(ctx context.Context, rootID, taskID, nodeID, reason string) error
	// ReconcileNodeStateForRouter 校正 Run 投影：把 node_states 对齐到 RunflowNode 行
	// 事实；显式目标是「已收尾但结论没被核对过」的节点时，顺带核实它（清 unverified，
	// 状态不动）。它不重跑节点、不唤醒 driver、不改任务状态 —— 改变执行仍是别的动作的事。
	ReconcileNodeStateForRouter(ctx context.Context, rootID, taskID, nodeID, reason string) (NodeStateReconcile, error)
	// PatchRunflowForRouter 直接修改当前 Run 的未触发子图。revision CAS
	// 冲突时，若补丁后置条件已经成立则视为成功（重放安全）。
	PatchRunflowForRouter(ctx context.Context, rootID, taskID, runID string, baseRevision int, patch WorkflowPatch, reason string) error
}

// SetNodeAdmin 装配节点级管理端口。装配期调用一次。
func (s *ActivityService) SetNodeAdmin(a ActivityNodeAdmin) {
	s.nodeAdmin = a
}

func (s *ActivityService) applyRouteSetNodeModel(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	if s.nodeAdmin == nil {
		return errors.New("set_node_model is not available: node admin not configured")
	}
	nodeID := strings.TrimSpace(action.NodeID)
	model := normalizeTaskModel(action.Model)
	if nodeID == "" || model == "" {
		return errors.New("set_node_model: node_id and model required")
	}
	if err := s.nodeAdmin.SetWorkflowNodeModelForRouter(ctx, task.RootID, decision.TaskID, nodeID, model, action.Reason); err != nil {
		return err
	}
	return s.recordNodeAdminNote(ctx, decision, task, "route-model:"+decision.ID+":"+strconv.Itoa(action.Seq),
		"已把节点「"+nodeID+"」的模型档改为 "+model+"，下一次重跑生效。")
}

// ActivityNodeSessionOperator is the explicit session-management extension:
// bind, unbind, create+bind, or restore a historical session.
type ActivityNodeSessionOperator interface {
	ApplyWorkflowNodeSessionOperationForRouter(ctx context.Context, rootID, taskID, nodeID, operation, sessionKey, reason string) error
}

func (s *ActivityService) applyRouteSetNodeSession(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	if s.nodeAdmin == nil {
		return errors.New("set_node_session is not available: node admin not configured")
	}
	nodeID := strings.TrimSpace(action.NodeID)
	sessionKey := strings.TrimSpace(action.BoundSessionKey)
	operation, err := normalizeNodeSessionOperation(action.SessionOperation)
	if err != nil {
		return err
	}
	if nodeID == "" {
		return errors.New("set_node_session: node_id required")
	}
	if (operation == SessionOpBind || operation == SessionOpRestore) && sessionKey == "" {
		return errors.New("set_node_session: session_key required")
	}
	operator, extended := s.nodeAdmin.(ActivityNodeSessionOperator)
	if !extended && operation != SessionOpBind {
		return fmt.Errorf("set_node_session: operation %s is not available", operation)
	}
	if extended {
		err = operator.ApplyWorkflowNodeSessionOperationForRouter(ctx, task.RootID, decision.TaskID, nodeID, operation, sessionKey, action.Reason)
	} else {
		err = s.nodeAdmin.SetWorkflowNodeSessionForRouter(ctx, task.RootID, decision.TaskID, nodeID, sessionKey, action.Reason)
	}
	if err != nil {
		return err
	}
	note := "已把节点「" + nodeID + "」的最新一次尝试绑到会话 " + sessionKey + "；绑定本身不续跑，需要继续时再决定重试。"
	switch operation {
	case SessionOpUnbind:
		note = "已解绑节点「" + nodeID + "」的当前会话；之后继续执行必须显式新建或指定会话。"
	case SessionOpNew:
		note = "已为节点「" + nodeID + "」新建并绑定会话 " + sessionKey + "；旧会话的迟到结果会被拒绝。"
	case SessionOpRestore:
		note = "已把节点「" + nodeID + "」恢复到历史会话 " + sessionKey + "；绑定本身不续跑。"
	}
	return s.recordNodeAdminNote(ctx, decision, task, "route-bind-session:"+decision.ID+":"+strconv.Itoa(action.Seq), note)
}

func (s *ActivityService) applyRouteSkipNode(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	if s.nodeAdmin == nil {
		return errors.New("skip_node is not available: node admin not configured")
	}
	nodeID := strings.TrimSpace(action.NodeID)
	if nodeID == "" {
		return errors.New("skip_node: node_id required")
	}
	if err := s.nodeAdmin.SkipWorkflowNodeForRouter(ctx, task.RootID, decision.TaskID, nodeID, action.Reason); err != nil {
		return err
	}
	return s.recordNodeAdminNote(ctx, decision, task, "route-skip:"+decision.ID+":"+strconv.Itoa(action.Seq),
		"已跳过节点「"+nodeID+"」，下游继续执行。")
}

func (s *ActivityService) applyRouteReconcileNodeState(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	if s.nodeAdmin == nil {
		return errors.New("reconcile_node_state is not available: node admin not configured")
	}
	reason := strings.TrimSpace(action.Body)
	if reason == "" {
		return errors.New("reconcile_node_state: reason required")
	}
	report, err := s.nodeAdmin.ReconcileNodeStateForRouter(ctx, task.RootID, decision.TaskID, strings.TrimSpace(action.NodeID), reason)
	if err != nil {
		return err
	}
	body := reconcileReportText(report)
	return s.recordNodeAdminNote(ctx, decision, task, "route-reconcile:"+decision.ID+":"+strconv.Itoa(action.Seq), body)
}

// reconcileReportText 把校正结果写成人话：改了什么、核实了哪些结论、哪些没动以及为什么。
func reconcileReportText(report NodeStateReconcile) string {
	parts := make([]string, 0, len(report.Changed)+len(report.Verified)+len(report.Skipped))
	for _, change := range report.Changed {
		parts = append(parts, change.NodeID+"："+change.From+"→"+change.To)
	}
	for _, verified := range report.Verified {
		parts = append(parts, verified.NodeID+"：结论已核实（"+verified.From+"→"+verified.To+"）")
	}
	for _, skip := range report.Skipped {
		parts = append(parts, skip.NodeID+"：未校正（"+skip.Reason+"）")
	}
	if len(parts) == 0 {
		return "节点投影已经与执行事实一致，无需校正。"
	}
	return "节点投影校正：" + strings.Join(parts, "；") + "。执行未被改动。"
}

func (s *ActivityService) applyRoutePatchRun(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	if s.nodeAdmin == nil {
		return errors.New("patch_run is not available: node admin not configured")
	}
	if action.Patch == nil || len(action.Patch.Operations) == 0 {
		return errors.New("patch_run: patch required")
	}
	if strings.TrimSpace(action.RunID) == "" {
		return errors.New("patch_run: run_id required")
	}
	baseRevision, err := strconv.Atoi(strings.TrimSpace(action.Patch.BaseRevision))
	if err != nil {
		return errors.New("patch_run: base_revision must be the run revision integer")
	}
	if err := s.nodeAdmin.PatchRunflowForRouter(ctx, task.RootID, decision.TaskID, action.RunID, baseRevision, *action.Patch, action.Reason); err != nil {
		return err
	}
	body := fmt.Sprintf("已直接修改运行中的 workflow（%d 个操作）", len(action.Patch.Operations))
	if reason := strings.TrimSpace(action.Reason); reason != "" {
		body += "：" + reason
	}
	return s.recordNodeAdminNote(ctx, decision, task, "route-patch:"+decision.ID+":"+strconv.Itoa(action.Seq), body)
}

// recordNodeAdminNote 落一条确定性的系统说明：节点级动作改的是执行路线，用户要在
// 任务详情里看得见「谁动了什么」，而不是只在日志里。task_activities 退役后落
// task_events 结构化事件；effect ID 由调用方给确定值，重放只会命中同一事件。
func (s *ActivityService) recordNodeAdminNote(ctx context.Context, decision *RouterDecision, task Task, id, body string) error {
	// 节点路线调整是执行过程记录，需要可查，但不需要用户动作。
	_, err := s.applyVisibleSystemNote(ctx, routerNote{
		ID:       id,
		TaskID:   decision.TaskID,
		Body:     body,
		Class:    ActivityClassDiagnostic,
	})
	return err
}
