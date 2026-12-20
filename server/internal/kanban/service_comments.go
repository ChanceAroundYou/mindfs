package kanban

import (
	"context"
	"errors"
)

type PostCommentServiceInput struct {
	RootID                string
	TaskID                string
	CommentID             string
	Author                string
	Role                  string
	Body                  string
	Type                  string
	WorkflowChoice        string
	WorkflowVersionID     string
	ExpectedRunflowNodeID string
}

// ErrRouterUnavailable 表示本次留言已经持久保留，但当前没有可负责决策的
// Router；调用方必须明确告知用户，不能回落到旧驱动或直接投递给节点。
var ErrRouterUnavailable = errors.New("router unavailable: comment preserved in message queue")

// PostComment 是任务普通留言的唯一入口：终态任务拒绝写入；其余留言先持久
// 入队，再由 Router 决定后续动作，绝不直接绑定 waiting 节点或唤醒旧 driver。
func (s *Service) PostComment(ctx context.Context, in PostCommentServiceInput) (TaskActivity, ContinueRequest, error) {
	norm, err := normalizePostCommentInput(PostCommentInput{
		TaskID: in.TaskID, CommentID: in.CommentID, Author: in.Author, Role: in.Role,
		Body: in.Body, Type: in.Type, WorkflowChoice: in.WorkflowChoice,
		WorkflowVersionID: in.WorkflowVersionID, ExpectedRunflowNodeID: in.ExpectedRunflowNodeID,
	})
	if err != nil {
		return TaskActivity{}, ContinueRequest{}, err
	}
	store, err := s.taskStore(in.RootID)
	if err != nil {
		return TaskActivity{}, ContinueRequest{}, err
	}
	task, err := store.GetTask(ctx, norm.TaskID)
	if err != nil {
		return TaskActivity{}, ContinueRequest{}, err
	}
	actSvc, err := s.ActivityServiceForRoot(task.RootID)
	if err != nil {
		return TaskActivity{}, ContinueRequest{}, err
	}
	act, queued, created, err := store.writePostComment(ctx, norm)
	if err != nil {
		return TaskActivity{}, ContinueRequest{}, err
	}
	if created {
		actSvc.broadcastCreated(&act)
	}
	return s.deliverPostCommentToRouter(ctx, store, actSvc, task, act, queued)
}
