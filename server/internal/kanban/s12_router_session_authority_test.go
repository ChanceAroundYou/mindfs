package kanban

// S12 Router 会话处置权验收（计划 2026-12-19 §19 的 B02 / B03）：
//
//   - B02：Router 对运行中节点 send_to_node(mode=interrupt) 是有界打断 ——
//     行保持 running、会话不变，消息排队续聊进同一会话；任务不被取消。
//   - B03：send_to_node(mode=queue) 对排队/待运行节点把消息持久化进队列，
//     绑定保留在命名的尝试上，Run 被唤醒去消费；节点不被启动。

import (
	"context"
	"testing"
)

// recordingRunResumer 记录 Router 决策触发的 run 唤醒，避免真起 driver。
type recordingRunResumer struct {
	reasons []string
}

func (r *recordingRunResumer) WakeWorkflowRun(_ context.Context, _, _ string, cause string) error {
	r.reasons = append(r.reasons, cause)
	return nil
}

// s12RouterDecisionFixture 按用户留言回合的形状构造一条待应用决策。
func s12RouterDecisionFixture(t *testing.T, activity *ActivityService, taskID, rootID, decisionID, userBody string) *RouterDecision {
	t.Helper()
	user, err := activity.QueueUserActivity(context.Background(), taskID, userBody, CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("QueueUserActivity: %v", err)
	}
	return &RouterDecision{
		ID: decisionID, TaskID: taskID, RootID: rootID, TurnID: "msg:" + user.ID,
		UserActivityID: user.ID, TriggerKind: RouterTriggerUserMessage,
		Status: RouterDecisionApplying, Actions: []RouterAction{},
	}
}

func findContinueRequest(t *testing.T, reqs []ContinueRequest, commentID string) *ContinueRequest {
	t.Helper()
	for i := range reqs {
		if reqs[i].CommentID == commentID {
			return &reqs[i]
		}
	}
	return nil
}

func TestInterruptKeepsRunningNodeAndContinuesSameSession(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "s12-int-session-task", "s12-int-session-run", workflowCommentTestGraph)
	build := startWorkflowAgentNode(t, store, run.ID, "build", "wf-session-orig")
	activity, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}

	decision := s12RouterDecisionFixture(t, activity, run.TaskID, root.ID, "dec-s12-int", "先停一下，改成做 X")
	decision.Actions = append(decision.Actions, RouterAction{
		Seq: 0, Kind: RouterActionSendToNode, NodeID: "build", Mode: "interrupt", Body: "停下当前步骤，改做 X",
	})
	if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("ApplyRouteActions: %v", err)
	}

	// 有界打断：行仍 running，会话不变 —— 不打断会话、不改行状态。
	row, err := store.WorkflowNodeRunByID(ctx, build.ID)
	if err != nil {
		t.Fatalf("WorkflowNodeRunByID: %v", err)
	}
	if row.Status != NodeRunRunning {
		t.Fatalf("node status = %q, want running (interrupt keeps the row running)", row.Status)
	}
	if row.SessionKey != "wf-session-orig" {
		t.Fatalf("node session = %q, want the original session kept", row.SessionKey)
	}

	// 打断落事件，用户与审计都看得见。
	events, err := store.ListEvents(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	foundInterrupt := false
	for _, e := range events {
		if e.Type == "node_interrupted_by_router" {
			foundInterrupt = true
		}
	}
	if !foundInterrupt {
		t.Fatal("node_interrupted_by_router event missing")
	}

	// 消息排队续聊进同一会话：绑定与队列都指向原会话。
	reqs, err := store.ListContinueRequests(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListContinueRequests: %v", err)
	}
	sendReq := findContinueRequest(t, reqs, "route-send:dec-s12-int:0")
	if sendReq == nil {
		t.Fatalf("route-send continue request missing in %+v", reqs)
	}
	if sendReq.Status != ContinueRequestQueued || sendReq.NodeRunID != build.ID || sendReq.SessionKey != "wf-session-orig" {
		t.Fatalf("send request = %+v, want queued to the node's original session", *sendReq)
	}
	msgs, err := store.MessageQueue().ListPending(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("pending messages = %d, want 1", len(msgs))
	}
	if msgs[0].Body != "停下当前步骤，改做 X" || msgs[0].NodeID != "build" || msgs[0].TargetSessionKey != "wf-session-orig" {
		t.Fatalf("queued message = %+v, want the router body queued to the original session", msgs[0])
	}

	// 任务没有被取消：打断处置的是节点回合，不是任务头。
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status == StatusCancelled || task.PublicState().Status == StatusCancelled {
		t.Fatalf("task status = %q, want not cancelled after node interrupt", task.Status)
	}
}

func TestRouterQueueModeDecisionPersistsMessage(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "s12-queue-task", "s12-queue-run", workflowCommentTestGraph)
	// 节点排队未启动：还没有会话。
	claimed, won, err := store.ClaimWorkflowNodeRun(ctx, NodeRun{
		ID: workflowNodeRunID(run.ID, "build", "", 0, 1), RunID: run.ID, NodeID: "build",
		Attempt: 1, Status: NodeRunQueued,
	})
	if err != nil || !won {
		t.Fatalf("ClaimWorkflowNodeRun: won=%v err=%v", won, err)
	}
	wakes := &recordingRunResumer{}
	svc.SetActivityRunResumer(wakes)
	activity, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}

	decision := s12RouterDecisionFixture(t, activity, run.TaskID, root.ID, "dec-s12-queue", "排队先做这一步")
	decision.Actions = append(decision.Actions, RouterAction{
		Seq: 0, Kind: RouterActionSendToNode, NodeID: "build", Mode: "queue", Body: "先做这一步",
	})
	if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("ApplyRouteActions: %v", err)
	}

	// 消息持久排队等待消费：目标是排队节点，会话尚空，等节点启动拿到会话后由正常投递路径消费。
	msgs, err := store.MessageQueue().ListPending(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("pending messages = %d, want 1", len(msgs))
	}
	if msgs[0].Body != "先做这一步" || msgs[0].NodeID != "build" || msgs[0].TargetKind != MessageTargetNode || msgs[0].TargetSessionKey != "" {
		t.Fatalf("queued message = %+v, want the router body persisted for the queued node", msgs[0])
	}

	// 绑定保留在命名的尝试上。
	reqs, err := store.ListContinueRequests(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListContinueRequests: %v", err)
	}
	sendReq := findContinueRequest(t, reqs, "route-send:dec-s12-queue:0")
	if sendReq == nil {
		t.Fatalf("route-send continue request missing in %+v", reqs)
	}
	if sendReq.Status != ContinueRequestQueued || sendReq.NodeRunID != claimed.ID {
		t.Fatalf("send request = %+v, want queued and bound to the named attempt", *sendReq)
	}

	// 节点没有被启动；Run 被唤醒去消费队列。
	row, err := store.WorkflowNodeRunByID(ctx, claimed.ID)
	if err != nil {
		t.Fatalf("WorkflowNodeRunByID: %v", err)
	}
	if row.Status != NodeRunQueued {
		t.Fatalf("node status = %q, want still queued (queue mode does not start the node)", row.Status)
	}
	if len(wakes.reasons) == 0 || wakes.reasons[len(wakes.reasons)-1] != "send_to_node" {
		t.Fatalf("wake reasons = %v, want a send_to_node wake", wakes.reasons)
	}
}