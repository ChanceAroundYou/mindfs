package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeNodeAnswerer struct {
	calls         int
	rootID        string
	taskID        string
	runflowNodeID string
	body          string
	activityID    string
	replay        bool
	err           error
}

func (f *fakeNodeAnswerer) AnswerWaitingWorkflowNode(_ context.Context, rootID, taskID, runflowNodeID, body, activityID string) (RunflowNode, bool, error) {
	f.calls++
	f.rootID, f.taskID, f.runflowNodeID, f.body, f.activityID = rootID, taskID, runflowNodeID, body, activityID
	if f.err != nil {
		return RunflowNode{}, false, f.err
	}
	return RunflowNode{ID: runflowNodeID, NodeID: "build", RunID: "run-route-answer"}, !f.replay, nil
}

func answerDecisionFixture(t *testing.T, taskID, runID, decisionID string) (*TaskStore, *ActivityService, *RouterDecision, *TaskActivity) {
	t.Helper()
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, taskID, runID, workflowCommentTestGraph)
	activity, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatalf("activity service: %v", err)
	}
	user, err := activity.QueueUserActivity(ctx, taskID, "我希望是A", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("QueueUserActivity: %v", err)
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	reply := activity.newAgentActivity(task, CommentWorkflowChoiceEmpty)
	if err := activity.activities.Insert(ctx, reply); err != nil {
		t.Fatalf("insert placeholder: %v", err)
	}
	decision := &RouterDecision{
		ID: decisionID, TaskID: taskID, RootID: root.ID, TurnID: "msg:" + user.ID,
		UserActivityID: user.ID, PlaceholderActivityID: reply.ID, Status: RouterDecisionApplying,
		TriggerKind: RouterTriggerUserMessage, Actions: []RouterAction{},
	}
	_ = run
	return store, activity, decision, reply
}

// 应用答复动作时，必须调到端口并把答复真的交给那个节点 —— 线上用户抱怨的
// 正是「转交之后什么都没发生」。task_activities 退役后（G-WTQ）回执不再落行：
// 「发生了」由节点重跑与 Router 会话转录里的这次工具调用承载，决策名下
// 不允许出现任何活动行。
func TestApplyRouteAnswerWaitingNodeHandsAnswerToNode(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, reply := answerDecisionFixture(t, "task-route-answer", "run-route-answer", "decision-route-answer")
	answerer := &fakeNodeAnswerer{}
	activity.SetNodeAnswerer(answerer)
	decision.Actions = append(decision.Actions, RouterAction{
		Seq: 0, Kind: RouterActionAnswerWaiting, Body: "我希望是A", RunflowNodeID: "run-route-answer:build::0:1",
	})
	if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("ApplyRouteActions: %v", err)
	}
	if answerer.calls != 1 || answerer.body != "我希望是A" || answerer.runflowNodeID != "run-route-answer:build::0:1" || answerer.activityID != decision.UserActivityID {
		t.Fatalf("port call = %+v, want the answer handed to the exact node run", answerer)
	}
	assertNoDecisionReplyRows(t, store, "task-route-answer", decision.ID)
	// 占位行也不许被回执改写：它保持未消费状态（失败收尾时才被结算）。
	got := reloadTestActivity(t, store, reply.ID)
	if got.Status != ActivityStatusPending || got.RouterDecisionID != "" || got.Body != "" {
		t.Fatalf("placeholder = %#v, want it untouched by the retired receipt", got)
	}
}

// 同一答复活动重放时端口按答复 ID 幂等收口：不能再声称「正在重跑」，也
// 不能再落任何行（#152 的假回执正是「说重跑了，实际什么都没发生」）。
func TestApplyRouteAnswerWaitingNodeReplayDoesNotClaimARerun(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, reply := answerDecisionFixture(t, "task-route-replay", "run-route-replay", "decision-route-replay")
	answerer := &fakeNodeAnswerer{replay: true}
	activity.SetNodeAnswerer(answerer)
	decision.Actions = append(decision.Actions, RouterAction{
		Seq: 0, Kind: RouterActionAnswerWaiting, Body: "我希望是A", RunflowNodeID: "run-route-replay:build::0:1",
	})
	if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("ApplyRouteActions: %v", err)
	}
	if answerer.activityID != decision.UserActivityID {
		t.Fatalf("replay answer id = %q, want the stable per-message idempotency key", answerer.activityID)
	}
	assertNoDecisionReplyRows(t, store, "task-route-replay", decision.ID)
	got := reloadTestActivity(t, store, reply.ID)
	if got.Status != ActivityStatusPending || got.Body != "" {
		t.Fatalf("placeholder = %#v, want the replay to leave no receipt behind", got)
	}
}

// 端口缺失/失败时必须落 failed 并让占位显示原因，不能假装成功。
func TestApplyRouteAnswerWaitingNodeFailureIsVisible(t *testing.T) {
	ctx := context.Background()

	t.Run("port_not_configured", func(t *testing.T) {
		store, activity, decision, reply := answerDecisionFixture(t, "task-route-no-port", "run-route-no-port", "decision-no-port")
		// ActivityServiceForRoot 在生产装配里挂好了端口；这条用例要的是「没挂」
		// 时明确失败，所以主动清掉。
		activity.SetNodeAnswerer(nil)
		decision.Actions = append(decision.Actions, RouterAction{
			Seq: 0, Kind: RouterActionAnswerWaiting, Body: "我希望是A", RunflowNodeID: "run-route-no-port:build::0:1",
		})
		if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
			t.Fatalf("InsertDecision: %v", err)
		}
		err := activity.ApplyRouteActions(ctx, decision)
		if err == nil || !strings.Contains(err.Error(), "not configured") {
			t.Fatalf("ApplyRouteActions err = %v, want the missing-port failure", err)
		}
		got := reloadTestActivity(t, store, reply.ID)
		if got.Status != ActivityStatusFailed || !strings.Contains(got.Summary, "not configured") {
			t.Fatalf("placeholder = %#v, want a visible failure", got)
		}
	})

	t.Run("node_already_moved_on", func(t *testing.T) {
		store, activity, decision, reply := answerDecisionFixture(t, "task-route-moved", "run-route-moved", "decision-moved")
		answerer := &fakeNodeAnswerer{err: errors.New("node run is success")}
		activity.SetNodeAnswerer(answerer)
		decision.Actions = append(decision.Actions, RouterAction{
			Seq: 0, Kind: RouterActionAnswerWaiting, Body: "我希望是A", RunflowNodeID: "run-route-moved:build::0:1",
		})
		if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
			t.Fatalf("InsertDecision: %v", err)
		}
		if err := activity.ApplyRouteActions(ctx, decision); err == nil {
			t.Fatal("apply succeeded although the node could not be answered")
		}
		got := reloadTestActivity(t, store, reply.ID)
		if got.Status != ActivityStatusFailed || !strings.Contains(got.Summary, "node run is success") {
			t.Fatalf("placeholder = %#v, want the real reason", got)
		}
	})
}
