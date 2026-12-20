package kanban

import (
	"context"
	"testing"
	"time"
)

// 任务终态后留言没人可投：状态仍是 blocked（不再排队），但必须留一张 needs_user
// 卡片。静默 blocked 正是 2026-12-07 报障「留言凭空消失」的来源。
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
	acts, err := store.ListActivities(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	notice := findAttentionByID(acts, "wf:comment:c1:blocked")
	if notice == nil {
		t.Fatalf("activities = %#v, want a visible not-delivered notice", acts)
	}
	if notice.Class != ActivityClassNeedsYou || notice.Severity != ActivitySeverityError {
		t.Fatalf("notice = %#v, want needs_you/error", notice)
	}

	// 重放同一次 reconcile 不得重复出卡（AppendTaskActivity 幂等）。
	if err := svc.reconcileWorkflowCommentsAfterRunflowNode(ctx, store, run, build, RunflowNodeCancelled); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	acts, err = store.ListActivities(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListActivities again: %v", err)
	}
	if got := countAttentionByID(acts, "wf:comment:c1:blocked"); got != 1 {
		t.Fatalf("notice rows = %d, want 1", got)
	}
}

func findAttentionByID(acts []TaskActivity, id string) *TaskActivity {
	for i := range acts {
		if acts[i].ID == id {
			return &acts[i]
		}
	}
	return nil
}

func countAttentionByID(acts []TaskActivity, id string) int {
	n := 0
	for i := range acts {
		if acts[i].ID == id {
			n++
		}
	}
	return n
}
