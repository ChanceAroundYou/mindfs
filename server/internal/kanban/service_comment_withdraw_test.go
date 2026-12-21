package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// 撤回要留下看得见的记录：撤了哪条、为什么撤。
func TestWithdrawQueuedCommentForRouterRecordsTheWithdrawal(t *testing.T) {
	ctx := context.Background()
	store, svc, _, root := newWorkflowCommentFixture(t, "task-withdraw-svc", "run-withdraw-svc", twoAgentGraph())
	if _, _, err := store.PostComment(ctx, PostCommentInput{
		TaskID: root.ID[:0] + "task-withdraw-svc", CommentID: "c-1", Author: "user", Role: RoleUser,
		Body: "别改这个文件", WorkflowChoice: CommentWorkflowChoiceEmpty,
	}); err != nil {
		t.Fatalf("PostComment: %v", err)
	}
	result, err := svc.WithdrawQueuedCommentForRouter(ctx, root.ID, "task-withdraw-svc", "c-1", "用户改主意了")
	if err != nil {
		t.Fatalf("WithdrawQueuedCommentForRouter: %v", err)
	}
	// 夹具里的 Run 没有活动 agent 节点，所以留言落在 pending_phase（同样是
	// 「还没投递」，同样撤得掉）。
	if result.From != ContinueRequestPendingPhase || result.Body != "别改这个文件" {
		t.Fatalf("result = %+v, want pending_phase/别改这个文件", result)
	}
	open, err := store.ListOpenWorkflowComments(ctx, "task-withdraw-svc")
	if err != nil {
		t.Fatalf("ListOpenWorkflowComments: %v", err)
	}
	if len(open) != 0 {
		t.Fatalf("open = %d, want 0", len(open))
	}
	events, err := store.ListEvents(ctx, "task-withdraw-svc")
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	found := false
	for _, ev := range events {
		if ev.Type == "comment_withdrawn" && strings.Contains(ev.Payload, "用户改主意了") {
			found = true
		}
	}
	if !found {
		t.Fatalf("events = %+v, want a comment_withdrawn record with the reason", events)
	}
}

// 已经投出去的留言撤不回：错误要说明它不在队列里。
func TestWithdrawRefusesACommentThatIsNotQueued(t *testing.T) {
	ctx := context.Background()
	store, svc, _, root := newWorkflowCommentFixture(t, "task-withdraw-miss", "run-withdraw-miss", twoAgentGraph())
	if _, _, err := store.PostComment(ctx, PostCommentInput{
		TaskID: "task-withdraw-miss", CommentID: "c-9", Author: "user", Role: RoleUser,
		Body: "还跑吗", WorkflowChoice: CommentWorkflowChoiceEmpty,
	}); err != nil {
		t.Fatalf("PostComment: %v", err)
	}
	if err := store.SetWorkflowCommentStatus(ctx, "task-withdraw-miss", "c-9", ContinueRequestConsumed, "nr-1", "sess-1"); err != nil {
		t.Fatalf("SetWorkflowCommentStatus: %v", err)
	}
	if _, err := svc.WithdrawQueuedCommentForRouter(ctx, root.ID, "task-withdraw-miss", "c-9", "试试"); !errors.Is(err, ErrCommentWithdrawNoTask) {
		t.Fatalf("err = %v, want ErrCommentWithdrawNoTask", err)
	}
	if _, err := svc.WithdrawQueuedCommentForRouter(ctx, root.ID, "task-withdraw-miss", "c-9", ""); err == nil {
		t.Fatalf("err = nil, want a missing-reason refusal")
	}
}

// 工具层测试随 router_withdraw_comment 一起移除（计划 24.4 删除项）：
// 撤回只剩服务层与 apply 路由（activity_route_comment_withdraw.go），上面两条
// 服务层用例继续钉行为。
