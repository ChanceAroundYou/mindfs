package kanban

import (
	"context"
	"strings"
)

// WorkflowNodeTerminator 收掉一个 NodeRun 背后的会话进程。与 WorkflowNodeCanceller
// 是两件事，必须分开：
//
//   - Canceller 只打断**当前回合**（CancelSessionTurn）。CLI 进程继续活着，等下一个
//     回合或永远挂着。
//   - Terminator 关掉**会话**，agent 池随之杀掉整棵进程树（acp 的 Setpgid 组长 +
//     killProcessTree）。
//
// 只有 Canceller 是 #22 那类事故的根因：节点被取消后进程不退出，下一轮 driver 看
// 到"还有活会话"就再拉一个新 attempt，同一个节点上叠出四五个还在跑的 claude，
// 而被取消那一轮的输出还会被 router_events 当成节点进展收走。
//
// 适配器缺失时调用方跳过（保持旧行为），不报错——legacy/测试装配可以没有这个端口。
type WorkflowNodeTerminator interface {
	TerminateWorkflowNode(ctx context.Context, nodeRun NodeRun) error
}

// SetWorkflowNodeTerminatorForRoot 绑定 root 感知的终止适配器。NodeRun 没有 root
// 列，关会话需要该 root 的 session manager，所以按 root 归置，与 canceller 同构。
func (s *Service) SetWorkflowNodeTerminatorForRoot(rootID string, t WorkflowNodeTerminator) {
	if s == nil || strings.TrimSpace(rootID) == "" {
		return
	}
	s.mu.Lock()
	if s.workflowTerminators == nil {
		s.workflowTerminators = map[string]WorkflowNodeTerminator{}
	}
	s.workflowTerminators[strings.TrimSpace(rootID)] = t
	s.mu.Unlock()
}

func (s *Service) workflowTerminatorFor(rootID string) WorkflowNodeTerminator {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.workflowTerminators[strings.TrimSpace(rootID)]; t != nil {
		return t
	}
	return nil
}