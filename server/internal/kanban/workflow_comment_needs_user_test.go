package kanban

import (
	"context"
	"strings"
	"testing"
)

// 节点失败/取消时，绑在它上面的留言不能静默变成 blocked。
//
// 现场：用户留言经 deliver_to_active_run 排队，节点随后失败；旧实现把留言标
// blocked，既不通知用户也不出卡，留言看起来「消失」。新行为是 needs_user：
// 出 needs_you 卡片，并说明重试节点会带着留言继续。

func TestWorkflowCommentBoundToFailedNodeBecomesNeedsUser(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-fail-task", "wf-fail-run", workflowCommentTestGraph)
	build := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	postTestComment(t, store, run.TaskID, "c1", "补充：先跑集成测试", "")

	node, _ := workflowNodeByID(run.Graph, "build")
	if _, err := svc.finishWorkflowNodeAttempt(ctx, store, run, node, build, RunflowNodeFail, WorkflowEventNodeFailed,
		map[string]any{"error": "compile failed"}, "compile failed"); err != nil {
		t.Fatalf("finishWorkflowNodeAttempt: %v", err)
	}

	reqs, err := store.ListContinueRequests(ctx, run.TaskID)
	if err != nil || len(reqs) != 1 {
		t.Fatalf("requests = %#v err=%v", reqs, err)
	}
	if reqs[0].Status != ContinueRequestNeedsUser {
		t.Fatalf("status = %q, want %q (silent blocked loses the comment)", reqs[0].Status, ContinueRequestNeedsUser)
	}
	// 出卡是 task_events 的 comment_attention 事件（G-WTQ 退役：不再落活动行）。
	events, err := store.ListEvents(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	var card *TaskEvent
	for i := range events {
		if events[i].Type == TaskEventCommentAttention && strings.Contains(events[i].ID, ":comments-needs-user") {
			card = &events[i]
		}
	}
	if card == nil {
		t.Fatalf("no comment attention event for the failed node: %#v", events)
	}
	body := commentAttentionBody(t, *card)
	if !strings.Contains(body, "重试") || !strings.Contains(body, "1 条留言") {
		t.Fatalf("card body = %q, want it to count the stuck comments and point at retry", body)
	}
}

func TestPendingPhaseCommentBindsWhenNextNodeGetsSession(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-phase-bind-task", "wf-phase-bind-run", workflowCommentTestGraph)
	req := postTestComment(t, store, run.TaskID, "c1", "空闲时发的留言", "")
	if req.Status != ContinueRequestPendingPhase {
		t.Fatalf("precondition: status = %q, want pending_phase", req.Status)
	}
	// 下一轮节点真正拿到会话时才绑定，避免抢跑绑到还没启动的节点上。
	build := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	if err := svc.attachCommentsToStartedAttempt(ctx, store, run.TaskID, build, "sess-build"); err != nil {
		t.Fatalf("attachCommentsToStartedAttempt: %v", err)
	}
	reqs, err := store.ListContinueRequests(ctx, run.TaskID)
	if err != nil || len(reqs) != 1 {
		t.Fatalf("requests = %#v err=%v", reqs, err)
	}
	if reqs[0].Status != ContinueRequestQueued || reqs[0].RunflowNodeID != build.ID {
		t.Fatalf("pending_phase comment = %#v, want queued on the next started node", reqs[0])
	}
}

func TestRetryAttemptRebindsNeedsUserComments(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-rebind-task", "wf-rebind-run", workflowCommentTestGraph)
	first := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	postTestComment(t, store, run.TaskID, "c1", "这条要跟着重试", "")
	if err := store.SetWorkflowCommentStatus(ctx, run.TaskID, "c1", ContinueRequestNeedsUser, first.ID, first.SessionKey); err != nil {
		t.Fatalf("mark needs_user: %v", err)
	}
	node, _ := workflowNodeByID(run.Graph, "build")
	finished, err := svc.finishWorkflowNodeAttempt(ctx, store, run, node, first, RunflowNodeFail, WorkflowEventNodeFailed,
		map[string]any{"error": "compile failed"}, "compile failed")
	if err != nil {
		t.Fatalf("finishWorkflowNodeAttempt: %v", err)
	}
	run, err = store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	retry, _, err := store.CreateRetryRunflowNode(ctx, run, finished)
	if err != nil {
		t.Fatalf("CreateRetryRunflowNode: %v", err)
	}
	if err := svc.rebindNeedsUserCommentsToAttempt(ctx, store, run.TaskID, retry, "sess-retry"); err != nil {
		t.Fatalf("rebindNeedsUserCommentsToAttempt: %v", err)
	}
	reqs, err := store.ListContinueRequests(ctx, run.TaskID)
	if err != nil || len(reqs) != 1 {
		t.Fatalf("requests = %#v err=%v", reqs, err)
	}
	if reqs[0].Status != ContinueRequestQueued || reqs[0].RunflowNodeID != retry.ID || reqs[0].SessionKey != "sess-retry" {
		t.Fatalf("request after rebind = %#v, want queued on the retry attempt", reqs[0])
	}
	items, err := store.MessageQueue().ListPending(ctx, run.TaskID)
	if err != nil || len(items) != 1 || items[0].NodeID != retry.NodeID || items[0].TargetSessionKey != "sess-retry" {
		t.Fatalf("queue after rebind = %#v err=%v", items, err)
	}
}
