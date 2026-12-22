package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
)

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

// 应用答复动作时，必须按统一 Ask 的 ask_id 领取并交回节点；task_activities
// 退役后（G-WTQ）回执不再落行。
func TestApplyRouteAnswerWaitingNodeHandsAnswerToNode(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, reply := answerDecisionFixture(t, "task-route-answer", "run-route-answer", "decision-route-answer")
	ask := seedLiveNodeAsk(t, store, "task-route-answer", "ask-route-answer")
	deliverer := &fakeQuestionDeliverer{}
	activity.SetNodeQuestionDeliverer(deliverer)
	decision.Actions = append(decision.Actions, RouterAction{
		Seq: 0, Kind: RouterActionAnswerWaiting, AskID: ask.ID, Answers: map[string]string{"q_0": "A"},
	})
	if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("ApplyRouteActions: %v", err)
	}
	if deliverer.calls != 1 || deliverer.rootID != decision.RootID || deliverer.sessionKey != ask.SessionKey ||
		deliverer.toolCallID != ask.ToolCallID || deliverer.answers["q_0"] != "A" {
		t.Fatalf("port call = %+v, want the answer handed to ask %s", deliverer, ask.ID)
	}
	assertNoDecisionReplyRows(t, store, "task-route-answer", decision.ID)
	got := reloadTestActivity(t, store, reply.ID)
	if got.Status != ActivityStatusPending || got.RouterDecisionID != "" || got.Body != "" {
		t.Fatalf("placeholder = %#v, want it untouched by the retired receipt", got)
	}
}

// 同一 Ask 的答复决策重放时不再重复投递，也不落任何行。
func TestApplyRouteAnswerWaitingNodeReplayDoesNotClaimARerun(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, reply := answerDecisionFixture(t, "task-route-replay", "run-route-replay", "decision-route-replay")
	ask := seedLiveNodeAsk(t, store, "task-route-replay", "ask-route-replay")
	deliverer := &fakeQuestionDeliverer{}
	activity.SetNodeQuestionDeliverer(deliverer)
	decision.Actions = append(decision.Actions, RouterAction{
		Seq: 0, Kind: RouterActionAnswerWaiting, AskID: ask.ID, Answers: map[string]string{"q_0": "A"},
	})
	if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("ApplyRouteActions: %v", err)
	}
	replay := *decision
	replay.ID = "decision-route-replay-2"
	replay.TurnID = decision.TurnID + "-2"
	if err := NewRouterStore(store.db).InsertDecision(ctx, &replay); err != nil {
		t.Fatalf("InsertDecision replay: %v", err)
	}
	if err := activity.ApplyRouteActions(ctx, &replay); err != nil {
		t.Fatalf("ApplyRouteActions replay: %v", err)
	}
	if deliverer.calls != 1 {
		t.Fatalf("deliverer calls = %d, want replay not to deliver twice", deliverer.calls)
	}
	assertNoDecisionReplyRows(t, store, "task-route-replay", replay.ID)
	got := reloadTestActivity(t, store, reply.ID)
	if got.Status != ActivityStatusPending || got.Body != "" {
		t.Fatalf("placeholder = %#v, want the replay to leave no receipt behind", got)
	}
}

// 投递端口缺失/失败时必须落 failed 并让占位显示原因，不能假装成功。
func TestApplyRouteAnswerWaitingNodeFailureIsVisible(t *testing.T) {
	ctx := context.Background()

	t.Run("port_not_configured", func(t *testing.T) {
		store, activity, decision, reply := answerDecisionFixture(t, "task-route-no-port", "run-route-no-port", "decision-no-port")
		ask := seedLiveNodeAsk(t, store, "task-route-no-port", "ask-no-port")
		activity.SetNodeQuestionDeliverer(nil)
		decision.Actions = append(decision.Actions, RouterAction{
			Seq: 0, Kind: RouterActionAnswerWaiting, AskID: ask.ID, Answers: map[string]string{"q_0": "A"},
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
		ask := seedLiveNodeAsk(t, store, "task-route-moved", "ask-moved")
		deliverer := &fakeQuestionDeliverer{err: errors.New("node run is success")}
		activity.SetNodeQuestionDeliverer(deliverer)
		decision.Actions = append(decision.Actions, RouterAction{
			Seq: 0, Kind: RouterActionAnswerWaiting, AskID: ask.ID, Answers: map[string]string{"q_0": "A"},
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
