package kanban

import (
	"context"
	"errors"
	"testing"
)

// 撤回是 G-WTN Task 3 的取消路径：入队之后必须有路可退，且只退还没投出去的。
func TestWithdrawQueuedCommentLeavesTheDeliveryQueue(t *testing.T) {
	store := newCommentTestStore(t)
	seedTask(t, store, "task-withdraw", StatusRunning)
	ctx := context.Background()
	if _, _, err := store.PostComment(ctx, PostCommentInput{
		TaskID: "task-withdraw", CommentID: "c-1", Author: "user", Role: RoleUser, Body: "改一下方向",
		WorkflowChoice: CommentWorkflowChoiceEmpty,
	}); err != nil {
		t.Fatalf("PostComment: %v", err)
	}
	if err := store.WithdrawWorkflowComment(ctx, "task-withdraw", "c-1"); err != nil {
		t.Fatalf("WithdrawWorkflowComment: %v", err)
	}
	open, err := store.ListOpenWorkflowComments(ctx, "task-withdraw")
	if err != nil {
		t.Fatalf("ListOpenWorkflowComments: %v", err)
	}
	if len(open) != 0 {
		t.Fatalf("open comments = %d, want 0: a withdrawn comment must not be delivered", len(open))
	}
	pending, err := (&OutboxService{Store: store}).ListPending(ctx, "task-withdraw")
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("pending outbox = %d, want 0: the projection must follow the withdrawal", len(pending))
	}
	// 行留着：撤回不是删证据。
	list, err := store.ListActivities(ctx, "task-withdraw")
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	if len(list) != 1 || list[0].Body != "改一下方向" {
		t.Fatalf("activities = %+v, want the comment body kept", list)
	}
}

// 投出去过的留言撤不回：那已经是会话里的事实，撤回只会伪造「没说过」。
func TestWithdrawRefusesAlreadyDeliveredComments(t *testing.T) {
	store := newCommentTestStore(t)
	seedTask(t, store, "task-consumed", StatusRunning)
	ctx := context.Background()
	if _, _, err := store.PostComment(ctx, PostCommentInput{
		TaskID: "task-consumed", CommentID: "c-2", Author: "user", Role: RoleUser, Body: "继续",
		WorkflowChoice: CommentWorkflowChoiceEmpty,
	}); err != nil {
		t.Fatalf("PostComment: %v", err)
	}
	if err := store.SetWorkflowCommentStatus(ctx, "task-consumed", "c-2", ContinueRequestConsumed, "nr-1", "sess-1"); err != nil {
		t.Fatalf("SetWorkflowCommentStatus: %v", err)
	}
	if err := store.WithdrawWorkflowComment(ctx, "task-consumed", "c-2"); !errors.Is(err, ErrCommentNotWithdrawable) {
		t.Fatalf("err = %v, want ErrCommentNotWithdrawable", err)
	}
	list, err := (&OutboxService{Store: store}).ListForTask(ctx, "task-consumed")
	if err != nil {
		t.Fatalf("ListForTask: %v", err)
	}
	if len(list) != 1 || list[0].Status != ContinueRequestConsumed {
		t.Fatalf("outbox = %+v, want the consumed row untouched", list)
	}
}
