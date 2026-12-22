package kanban

import (
	"context"
	"errors"
)

// NodeQuestionDeliverer 把 Router 代答的 Node 提问交给节点正在等待的 agent
// 会话。生产由 api.AppContext 实现；单测可注入假实现。
type NodeQuestionDeliverer interface {
	DeliverNodeQuestionAnswer(ctx context.Context, rootID, sessionKey, toolCallID string, answers map[string]string) error
}

// PendingAskStoreForRoot 返回某 root 的 PendingAsk 存储，供跨包（WS 回答入口、
// AppContext 协调器）访问统一待办表。
func (s *Service) PendingAskStoreForRoot(rootID string) (*PendingAskStore, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return nil, err
	}
	return NewPendingAskStore(store.db), nil
}

// SetNodeQuestionDeliverer 装配 Node 提问代答的投递端口。装配期调用一次。
func (s *Service) SetNodeQuestionDeliverer(port NodeQuestionDeliverer) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.questionDeliverer = port
	s.mu.Unlock()
}

func (s *Service) questionDelivererSnapshot() NodeQuestionDeliverer {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.questionDeliverer
}

// DeliverNodeQuestionAnswer 由 ActivityService 的路由动作调用；未装配端口时
// 报错而不是假装送达，避免 PendingAsk 被提前确认。
func (s *Service) DeliverNodeQuestionAnswer(ctx context.Context, rootID, sessionKey, toolCallID string, answers map[string]string) error {
	if isWorkflowQuestionToolCallID(toolCallID) {
		return s.deliverWorkflowQuestionAskAnswer(ctx, rootID, sessionKey, toolCallID, answers)
	}
	port := s.questionDelivererSnapshot()
	if port == nil {
		return errors.New("node question deliverer not configured")
	}
	return port.DeliverNodeQuestionAnswer(ctx, rootID, sessionKey, toolCallID, answers)
}
