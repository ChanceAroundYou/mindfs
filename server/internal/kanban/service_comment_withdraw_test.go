package kanban

import (
	"context"
	"encoding/json"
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

// 工具层：目标只能是本轮 brief 里列着的排队留言，且必须带理由。
func TestWithdrawCommentToolTargetsOnlyQueuedComments(t *testing.T) {
	ctx := context.Background()
	store, _, _, _ := newWorkflowCommentFixture(t, "task-withdraw-tool", "run-withdraw-tool", twoAgentGraph())
	if _, _, err := store.PostComment(ctx, PostCommentInput{
		TaskID: "task-withdraw-tool", CommentID: "c-1", Author: "user", Role: RoleUser,
		Body: "先别动", WorkflowChoice: CommentWorkflowChoiceEmpty,
	}); err != nil {
		t.Fatalf("PostComment: %v", err)
	}
	env := nodeAdminToolEnv(t, store, "task-withdraw-tool")
	queued, err := pendingComments(ctx, store, "task-withdraw-tool")
	if err != nil {
		t.Fatalf("pendingComments: %v", err)
	}
	if len(queued) != 1 {
		t.Fatalf("queued = %+v, want exactly c-1", queued)
	}
	env.brief.Execution = &ExecutionObservation{PendingComments: queued}
	tool := toolByName(t, env, "router_withdraw_comment")
	if _, err := tool.Handler(ctx, json.RawMessage(`{"comment_id":"ghost","reason":"x"}`)); err == nil {
		t.Fatalf("err = nil, want a refusal for an unqueued comment")
	}
	if _, err := tool.Handler(ctx, json.RawMessage(`{"comment_id":"c-1"}`)); err == nil {
		t.Fatalf("err = nil, want a refusal for a missing reason")
	}
	if _, err := tool.Handler(ctx, json.RawMessage(`{"comment_id":"c-1","reason":"用户改主意"}`)); err != nil {
		t.Fatalf("handler: %v", err)
	}
	actions := calledActions(t, env)
	if len(actions) != 1 || actions[0].Kind != RouterActionWithdrawComment || actions[0].CommentID != "c-1" {
		t.Fatalf("actions = %+v", actions)
	}
	if err := validateRouterActions(env.brief, actions, RouterConfig{}.Normalized()); err != nil {
		t.Fatalf("validateRouterActions: %v", err)
	}
}
