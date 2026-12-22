package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// QueuedComment 是排队里一条还没投递的留言。
type QueuedComment struct {
	CommentID     string `json:"comment_id"`
	Status        string `json:"status"`
	RunflowNodeID string `json:"node_run_id,omitempty"`
	SessionKey    string `json:"session_key,omitempty"`
	Body          string `json:"body,omitempty"`
	CreatedAt     string `json:"created_at,omitempty"`
}

// CommentWithdraw 是一次撤回的结果。
type CommentWithdraw struct {
	TaskID    string `json:"task_id"`
	CommentID string `json:"comment_id"`
	From      string `json:"from"`
	Body      string `json:"body,omitempty"`
	Reason    string `json:"reason"`
}

var ErrCommentWithdrawNoTask = errors.New("task has no withdrawable queued comment")

// ListPendingComments 返回本任务还能被撤回的留言（FIFO）。
func (s *Service) ListPendingComments(ctx context.Context, rootID, taskID string) ([]QueuedComment, error) {
	store, _, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return nil, err
	}
	return pendingComments(ctx, store, taskID)
}

// pendingComments 与投递侧同口径：queued / pending_phase。
func pendingComments(ctx context.Context, store *TaskStore, taskID string) ([]QueuedComment, error) {
	rows, err := store.ListOpenWorkflowComments(ctx, taskID)
	if err != nil {
		return nil, err
	}
	out := make([]QueuedComment, 0, len(rows))
	for _, r := range rows {
		out = append(out, QueuedComment{
			CommentID:     r.CommentID,
			Status:        r.Status,
			RunflowNodeID: r.RunflowNodeID,
			SessionKey:    r.SessionKey,
			Body:          truncateRouterText(strings.TrimSpace(r.Body), routerBriefNodeExcerpt),
			CreatedAt:     r.CreatedAt.UTC().Format(time.RFC3339),
		})
	}
	return out, nil
}

func findQueuedComment(rows []QueuedComment, commentID string) (QueuedComment, bool) {
	for _, c := range rows {
		if c.CommentID == commentID {
			return c, true
		}
	}
	return QueuedComment{}, false
}

// WithdrawQueuedCommentForRouter 撤回一条还没投递的排队留言。
func (s *Service) WithdrawQueuedCommentForRouter(ctx context.Context, rootID, taskID, commentID, reason string) (CommentWithdraw, error) {
	if s == nil {
		return CommentWithdraw{}, errors.New("kanban service not configured")
	}
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return CommentWithdraw{}, err
	}
	commentID = strings.TrimSpace(commentID)
	reason = strings.TrimSpace(reason)
	if commentID == "" {
		return CommentWithdraw{}, errors.New("comment id required")
	}
	if reason == "" {
		return CommentWithdraw{}, errors.New("withdraw reason required")
	}
	rows, err := pendingComments(ctx, store, task.ID)
	if err != nil {
		return CommentWithdraw{}, err
	}
	queued, ok := findQueuedComment(rows, commentID)
	if !ok {
		return CommentWithdraw{}, fmt.Errorf("%w: %s is not queued (or was delivered already)", ErrCommentWithdrawNoTask, commentID)
	}
	if err := store.WithdrawWorkflowComment(ctx, task.ID, commentID); err != nil {
		return CommentWithdraw{}, err
	}
	result := CommentWithdraw{TaskID: task.ID, CommentID: commentID, From: queued.Status, Body: queued.Body, Reason: reason}
	if err := recordCommentWithdraw(ctx, store, task, result); err != nil {
		return CommentWithdraw{}, err
	}
	return result, nil
}

// recordCommentWithdraw 留一条看得见的记录：谁撤的、撤了哪条、正文是什么。
func recordCommentWithdraw(ctx context.Context, store *TaskStore, task Task, result CommentWithdraw) error {
	return store.AddEvent(ctx, TaskEvent{
		ID:        newID("event"),
		TaskID:    task.ID,
		Type:      "comment_withdrawn",
		CreatedAt: time.Now().UTC(),
		Payload: eventPayload(map[string]any{
			"comment_id": result.CommentID,
			"from":       result.From,
			"reason":     result.Reason,
			"body":       result.Body,
		}),
	})
}
