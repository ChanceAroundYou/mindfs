package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

type fakeQuestionDeliverer struct {
	calls      int
	rootID     string
	sessionKey string
	toolCallID string
	answers    map[string]string
	err        error
}

func (f *fakeQuestionDeliverer) DeliverNodeQuestionAnswer(_ context.Context, rootID, sessionKey, toolCallID string, answers map[string]string) error {
	f.calls++
	f.rootID, f.sessionKey, f.toolCallID = rootID, sessionKey, toolCallID
	f.answers = answers
	return f.err
}

func seedLiveNodeAsk(t *testing.T, store *TaskStore, taskID, askID string) PendingAsk {
	t.Helper()
	ask, err := NewPendingAskStore(store.db).CreatePendingAsk(context.Background(), PendingAskCreate{
		ID: askID, TaskID: taskID, RunflowID: "run-answer-ask", NodeID: "build",
		Source: PendingAskSourceNode, Kind: PendingAskKindQuestion,
		SessionKey: "sess-answer-ask", ToolCallID: "call-answer-ask",
		Questions:  []PendingAskQuestion{{ID: "q_0", Question: "选哪个？", Options: []PendingAskOption{{ID: "o_0", Label: "A"}, {ID: "o_1", Label: "B"}}}},
		DecisionID: "ask-decision:" + askID,
	})
	if err != nil {
		t.Fatalf("create pending ask: %v", err)
	}
	return ask
}

func TestRouterAnswerAskClaimsDeliversAndAcknowledges(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, _ := answerDecisionFixture(t, "task-answer-ask-live", "run-answer-ask", "decision-answer-ask-live")
	ask := seedLiveNodeAsk(t, store, "task-answer-ask-live", "ask-live-1")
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
	if deliverer.calls != 1 || deliverer.sessionKey != ask.SessionKey || deliverer.toolCallID != ask.ToolCallID || deliverer.answers["q_0"] != "A" {
		t.Fatalf("deliver = %+v, want session/tool/answer delivered", deliverer)
	}
	got, err := NewPendingAskStore(store.db).GetPendingAsk(ctx, ask.ID)
	if err != nil || got.Status != PendingAskStatusDelivered || got.AnswerClaimedBy != PendingAskActorRouter {
		t.Fatalf("delivered ask = %#v, %v", got, err)
	}
}

func TestRouterAnswerAskReleasesClaimWhenDeliveryFails(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, _ := answerDecisionFixture(t, "task-answer-ask-fail", "run-answer-ask-fail", "decision-answer-ask-fail")
	ask := seedLiveNodeAsk(t, store, "task-answer-ask-fail", "ask-live-fail")
	deliverer := &fakeQuestionDeliverer{err: errors.New("session unavailable")}
	activity.SetNodeQuestionDeliverer(deliverer)
	decision.Actions = append(decision.Actions, RouterAction{
		Seq: 0, Kind: RouterActionAnswerWaiting, AskID: ask.ID, Answers: map[string]string{"q_0": "A"},
	})
	if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	if err := activity.ApplyRouteActions(ctx, decision); err == nil {
		t.Fatal("ApplyRouteActions succeeded despite delivery error")
	}
	got, err := NewPendingAskStore(store.db).GetPendingAsk(ctx, ask.ID)
	if err != nil || got.Status != PendingAskStatusPending || got.AnswerClaimToken != "" {
		t.Fatalf("released ask = %#v, %v", got, err)
	}
}

func TestRouterAnswerAskToolRecordsAskActionAndRejectsRouterSource(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-answer-ask-tool", "run-answer-ask-tool", workflowCommentTestGraph)
	ask := seedLiveNodeAsk(t, store, "task-answer-ask-tool", "ask-tool-1")
	brief := briefFor(t, store, run.TaskID)
	env := &routerToolEnv{store: store, brief: brief, collector: newRouterTurnCollector(RouterConfig{})}
	var spec *RouterToolSpec
	for _, candidate := range env.tools() {
		if candidate.Name == "router_answer_ask" {
			spec = &candidate
			break
		}
	}
	if spec == nil {
		t.Fatal("router_answer_ask is not exposed")
	}
	raw, _ := json.Marshal(map[string]any{"ask_id": ask.ID, "answers": map[string]any{"q_0": "B"}})
	if _, err := spec.Handler(ctx, raw); err != nil {
		t.Fatalf("answer handler: %v", err)
	}
	actions := env.collector.snapshot()
	if len(actions) != 1 || actions[0].Kind != RouterActionAnswerWaiting || actions[0].AskID != ask.ID || actions[0].Answers["q_0"] != "B" {
		t.Fatalf("actions = %#v", actions)
	}

	routerAsk, err := NewPendingAskStore(store.db).CreatePendingAsk(ctx, PendingAskCreate{
		ID: "ask-router-own", TaskID: "task-answer-ask-tool", Source: PendingAskSourceRouter,
		Kind: PendingAskKindQuestion, SessionKey: "router-sess", ToolCallID: "router-call",
		Questions:  []PendingAskQuestion{{ID: "q_0", Question: "继续吗？", AllowFreeText: true}},
		DecisionID: "router-ask-decision",
	})
	if err != nil {
		t.Fatalf("create router ask: %v", err)
	}
	raw, _ = json.Marshal(map[string]any{"ask_id": routerAsk.ID, "answers": map[string]any{"q_0": "继续"}})
	if _, err := spec.Handler(ctx, raw); err == nil {
		t.Fatal("router answered its own ask_user")
	}
}
