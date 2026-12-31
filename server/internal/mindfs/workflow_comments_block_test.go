package mindfs

import (
	"context"
	"testing"
	"time"
)

// 任务终态后留言没人可投：状态仍是 blocked（不再排队），但必须留一张用户可见的
// comment_attention 事件。静默 blocked 正是 2026-12-07 报障「留言凭空消失」的来源。
func TestBlockedCommentsLeaveVisibleNotDeliveredNotice(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-block-task", "wf-block-run", workflowCommentTestGraph)
	build := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	postTestComment(t, store, run.TaskID, "c1", "别忘了我", "")

	if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusCancelled, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}
	if err := store.FinishRunflowNode(ctx, build, RunflowNodeCancelled, nil, time.Now().UTC(), WorkflowEventNodeCancelled, nil); err != nil {
		t.Fatalf("FinishRunflowNode: %v", err)
	}
	if err := svc.reconcileWorkflowCommentsAfterRunflowNode(ctx, store, run, build, RunflowNodeCancelled); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	rows, err := store.ListOpenWorkflowComments(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListOpenWorkflowComments: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("open comments = %#v, want none after blocking", rows)
	}
	reqs, err := store.ListContinueRequests(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListContinueRequests: %v", err)
	}
	if len(reqs) != 1 || reqs[0].Status != ContinueRequestBlocked {
		t.Fatalf("continue requests = %#v, want one blocked", reqs)
	}
	// G-WTQ 退役：出卡是 task_events 的 comment_attention 事件，不再落活动行。
	events, err := store.ListEvents(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	notice := findCommentAttentionByID(events, "wf:comment:c1:blocked")
	if notice == nil {
		t.Fatalf("events = %#v, want a visible not-delivered notice", events)
	}
	if body := commentAttentionBody(t, *notice); body == "" {
		t.Fatalf("notice payload = %q, want a body", notice.Payload)
	}

	// 重放同一次 reconcile 不得重复出卡（AddEventOnce 按事件 ID 去重）。
	if err := svc.reconcileWorkflowCommentsAfterRunflowNode(ctx, store, run, build, RunflowNodeCancelled); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	events, err = store.ListEvents(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListEvents again: %v", err)
	}
	if got := countCommentAttentionByID(events, "wf:comment:c1:blocked"); got != 1 {
		t.Fatalf("notice events = %d, want 1", got)
	}
}

func findCommentAttentionByID(events []TaskEvent, id string) *TaskEvent {
	for i := range events {
		if events[i].Type == TaskEventCommentAttention && events[i].ID == id {
			return &events[i]
		}
	}
	return nil
}

func countCommentAttentionByID(events []TaskEvent, id string) int {
	n := 0
	for i := range events {
		if events[i].Type == TaskEventCommentAttention && events[i].ID == id {
			n++
		}
	}
	return n
}
