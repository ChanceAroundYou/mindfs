package mindfs

import (
	"errors"
)

// 固化 workflow 审批的执行侧已迁到统一 pending_asks（2026-12-21）：
// 创建见 ActivityService.createWorkflowPublishPendingAsk（调用方在
// activity_route_workflow_publish.go 与 workflow_runflow_save.go），决议与执行见
// Service.AnswerWorkflowPublishApproval（pending_ask_workflow_publish.go）。
// Activity 影子卡不再写入，也不再是决议锚点。本文件只保留错误词汇与目录寻址。

var (
	// ErrWorkflowPublishNotFound / ErrWorkflowPublishDecided 是旧 Activity 卡时代的
	// 决议错误；统一审批路径用 ErrPendingAskNotFound / ErrPendingAskNotOpen。
	// 保留只为兼容旧调用方与历史行的只读路径。
	ErrWorkflowPublishNotFound = errors.New("workflow publish request not found")
	ErrWorkflowPublishDecided  = errors.New("workflow publish request already decided")
)

// activityServiceForRoot 取该 root 的 ActivityService —— 控制面 store 挂在它上面。
func (s *Service) activityServiceForRoot(rootID string) *WorkflowStore {
	svc, err := s.ActivityServiceForRoot(rootID)
	if err != nil || svc == nil {
		return nil
	}
	return svc.workflows
}
