package kanban

import "strings"

func (rs *RouterService) agent() RouterAgent {
	if rs == nil || rs.service == nil {
		return nil
	}
	rs.service.mu.Lock()
	defer rs.service.mu.Unlock()
	return rs.service.routerAgent
}

func (rs *RouterService) taskStore() *TaskStore {
	if rs == nil || rs.service == nil {
		return nil
	}
	store, err := rs.service.taskStore(rs.rootID)
	if err != nil {
		return nil
	}
	return store
}

// SetApprovalCreator 装配 L3 审批落库端口（生产在 M4 Task 13 接入）。
func (s *Service) SetApprovalCreator(creator ApprovalCreator) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.approvalCreator = creator
	s.mu.Unlock()
}

// ApprovalCreator 返回已装配的 L3 审批落库端口；nil 表示尚未接入。
func (s *Service) ApprovalCreator() ApprovalCreator {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.approvalCreator
}

// SetApprovalUserProvider 装配审批类 pending_asks 的用户 ID 提供者。装配期调用一次。
func (s *Service) SetApprovalUserProvider(fn func() string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.approvalUser = fn
	s.mu.Unlock()
}

// ApprovalUser 返回审批类待办的用户 ID；空串表示未装配或提供者为空。审批类
// pending_asks 必须有用户身份（校验器拒绝空 UserID），调用方据此显式失败。
func (s *Service) ApprovalUser() string {
	if s == nil || s.approvalUser == nil {
		return ""
	}
	return strings.TrimSpace(s.approvalUser())
}
