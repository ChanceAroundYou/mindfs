package kanban

import (
	"context"
	"errors"
	"testing"
)

// applyDeliverFixture 起一个运行中的 agent 节点，并准备一条待 deliver 的用户留言。
func applyDeliverFixture(t *testing.T, name string) (*TaskStore, *ActivityService, *RouterDecision, RunflowNode) {
	t.Helper()
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-"+name, "run-"+name, workflowCommentTestGraph)
	build := startWorkflowAgentNode(t, store, run.ID, "build", "sess-"+name)
	activity, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatalf("activity service: %v", err)
	}
	user, err := activity.QueueUserActivity(ctx, run.TaskID, "补充一句", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("QueueUserActivity: %v", err)
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	reply := activity.newAgentActivity(task, CommentWorkflowChoiceEmpty)
	if err := activity.activities.Insert(ctx, reply); err != nil {
		t.Fatalf("insert placeholder: %v", err)
	}
	decision := &RouterDecision{
		ID: "decision-" + name, TaskID: run.TaskID, RootID: root.ID, TurnID: "msg:" + user.ID,
		UserActivityID: user.ID, PlaceholderActivityID: reply.ID, Status: RouterDecisionApplying,
		TriggerKind: RouterTriggerUserMessage,
		Actions:     []RouterAction{{Seq: 0, Kind: RouterActionDeliver}},
	}
	// ClaimAppliedSeq 认的是已落库的决策行；不插就会静默跳过动作。
	if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	return store, activity, decision, build
}

// 支持 steer 的适配器：留言在节点运行中直送，状态离开 open 队列，节点收尾不重投。
func TestDeliverSteersIntoRunningNode(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, build := applyDeliverFixture(t, "steer-ok")
	var got WorkflowCommentSteerInput
	activity.SetWorkflowCommentSteerer(func(_ context.Context, in WorkflowCommentSteerInput) (WorkflowCommentSteerReceipt, error) {
		got = in
		return WorkflowSteerConfirmed, nil
	})
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("ApplyRouteActions: %v", err)
	}
	if got.RunflowNodeID != build.ID || got.SessionKey != "sess-steer-ok" || got.Body != "补充一句" {
		t.Fatalf("steer input = %#v", got)
	}
	reqs, err := store.ListContinueRequests(ctx, decision.TaskID)
	if err != nil {
		t.Fatalf("ListContinueRequests: %v", err)
	}
	// steer_confirmed 是终态：留言已经直送进会话，队列里不再留行。
	if len(reqs) != 0 {
		t.Fatalf("requests = %#v, want the steered comment off the queue", reqs)
	}
}

// 适配器明确拒绝：保持 queued，节点收尾按既有 FIFO 投递。
func TestDeliverFallsBackToFIFOWhenSteerRejected(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, _ := applyDeliverFixture(t, "steer-rejected")
	activity.SetWorkflowCommentSteerer(func(context.Context, WorkflowCommentSteerInput) (WorkflowCommentSteerReceipt, error) {
		return WorkflowSteerRejected, nil
	})
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("ApplyRouteActions: %v", err)
	}
	reqs, err := store.ListContinueRequests(ctx, decision.TaskID)
	if err != nil {
		t.Fatalf("ListContinueRequests: %v", err)
	}
	if len(reqs) != 1 || reqs[0].Status != ContinueRequestQueued {
		t.Fatalf("requests = %#v, want one queued", reqs)
	}
	if acts, _ := store.ListActivities(ctx, decision.TaskID); findAttentionByID(acts, "wf:comment:"+decision.UserActivityID+":steer-unknown") != nil {
		t.Fatal("rejected steer must not leave an unknown notice")
	}
}

// 结果不可判定：标 unknown（永不自动重放）并落一张可见的未送达卡片。
func TestDeliverMarksUnknownSteerAsNotAutoReplayed(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, _ := applyDeliverFixture(t, "steer-unknown")
	activity.SetWorkflowCommentSteerer(func(context.Context, WorkflowCommentSteerInput) (WorkflowCommentSteerReceipt, error) {
		return "", errors.New("steer transport timeout")
	})
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("ApplyRouteActions: %v", err)
	}
	reqs, err := store.ListContinueRequests(ctx, decision.TaskID)
	if err != nil {
		t.Fatalf("ListContinueRequests: %v", err)
	}
	if len(reqs) != 1 || reqs[0].Status != CommentStatusUnknown {
		t.Fatalf("requests = %#v, want one unknown", reqs)
	}
	acts, err := store.ListActivities(ctx, decision.TaskID)
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	if findAttentionByID(acts, "wf:comment:"+decision.UserActivityID+":steer-unknown") == nil {
		t.Fatalf("activities = %#v, want a visible unknown notice", acts)
	}
	open, err := store.ListOpenWorkflowComments(ctx, decision.TaskID)
	if err != nil {
		t.Fatalf("ListOpenWorkflowComments: %v", err)
	}
	if len(open) != 0 {
		t.Fatalf("open comments = %#v, unknown must not be replayed", open)
	}
}
