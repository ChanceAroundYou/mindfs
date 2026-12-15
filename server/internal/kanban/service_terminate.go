package kanban

import "context"

// Terminate 是旧的「终止」动词，现为 Pause 的一版弃用别名：
// stop 统一为 pause，任务落可恢复的 paused 而不是 waiting_user。
// 保留函数与 HTTP 路由只为兼容旧客户端/脚本；新代码应调用 Pause。
func (s *Service) Terminate(ctx context.Context, in MoveInput) (TaskDetail, error) {
	return s.Pause(ctx, in)
}

// SetSessionTurnCanceller 装配「按会话打断当前回合」的端口。装配期调用一次。
func (s *Service) SetSessionTurnCanceller(fn func(ctx context.Context, rootID, sessionKey string) error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.sessionTurnCanceller = fn
	s.mu.Unlock()
}

func (s *Service) sessionTurnCancellerFn() func(ctx context.Context, rootID, sessionKey string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionTurnCanceller
}

// turnTerminationsRegistry 返回跨 ActivityService 实例共享的终止登记簿。
func (s *Service) turnTerminationsRegistry() *TurnTerminations {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.turnTerminations == nil {
		s.turnTerminations = newTurnTerminations()
	}
	return s.turnTerminations
}

// inspectionDedupeRegistry 返回跨 ActivityService 实例共享的巡检去重登记簿（S5）。
// 与 turnTerminationsRegistry 同构：进程内一份，懒建（零值 Service 也能用）。
func (s *Service) inspectionDedupeRegistry() *InspectionDedupe {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inspectionDedupe == nil {
		s.inspectionDedupe = newInspectionDedupe()
	}
	return s.inspectionDedupe
}
