package kanban

import "context"

// 留言中途注入（Plan 2026-12-08 批次 4 / D4）。
//
// 留言绑定到运行中的节点后，若适配器支持 steer，就在 agent loop 边界直接送进去，
// 不必等节点收尾。不支持时回执 rejected，调用方保持既有 FIFO；回执 unknown 时
// 结果不可判定，**永不自动重放**（spec 2026-11-09）。

type WorkflowCommentSteerReceipt string

const (
	WorkflowSteerConfirmed WorkflowCommentSteerReceipt = "confirmed"
	WorkflowSteerSent      WorkflowCommentSteerReceipt = "sent"
	WorkflowSteerRejected  WorkflowCommentSteerReceipt = "rejected"
	WorkflowSteerUnknown   WorkflowCommentSteerReceipt = "unknown"
)

// WorkflowCommentSteerInput 足够适配器定位池内会话：节点行上的 agent 决定
// pool key 前缀，session key 定位会话本身。
type WorkflowCommentSteerInput struct {
	RootID        string
	TaskID        string
	RunflowNodeID string
	SessionKey    string
	Body          string
}

// ActivityCommentSteerer 是 ActivityService 的中途注入端口。nil = 不支持。
type ActivityCommentSteerer func(ctx context.Context, in WorkflowCommentSteerInput) (WorkflowCommentSteerReceipt, error)

// SetWorkflowCommentSteerer 挂上中途注入端口，装配期调用一次。
func (s *Service) SetWorkflowCommentSteerer(fn ActivityCommentSteerer) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.workflowCommentSteerer = fn
	s.mu.Unlock()
}

func (s *Service) workflowCommentSteererFn() ActivityCommentSteerer {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workflowCommentSteerer
}

// SetWorkflowCommentSteerer 挂上中途注入端口，装配期调用一次。
func (s *ActivityService) SetWorkflowCommentSteerer(fn ActivityCommentSteerer) {
	if s != nil {
		s.commentSteerer = fn
	}
}
