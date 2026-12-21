package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

func newQuestionJourney(t *testing.T) (*routeFixture, *questionJourneyNodeRunner) {
	t.Helper()
	f := newRouteFixture(t, RouterModeCoordinate)
	f.router.Close()
	waitForCondition(t, func() bool { return !f.router.coordinateLoopActive() })
	f.svc.SetRouterConfig(RouterConfig{
		Mode:        RouterModeCoordinate,
		IdleClose:   time.Hour,
		Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn},
	})
	f.svc.SetParallelBranches(true)

	runner := &questionJourneyNodeRunner{
		attempts: map[string]int{},
		prompts:  map[string][]string{},
	}
	return f, runner
}

func TestRouterJourneyScenario3ThreeQuestionsOneUserChoice(t *testing.T) {
	ctx := context.Background()
	f, r := newQuestionJourney(t)
	qs := map[string]string{"node-a": "使用哪个构建命令？", "node-b": "使用哪个测试命令？", "node-c": "发布策略选 A 还是 B？"}
	r.questions = qs
	f.svc.SetWorkflowNodeRunner(r)
	answers := map[string]string{"node-a": "make build", "node-b": "make test", "node-c": "用户选择：A"}
	answer := func(id string) scriptedRouterCall {
		return scriptedRouterCall{tool: "router_answer_ask", args: map[string]any{"node_id": id, "body": answers[id], "session_mode": "continue"}}
	}
	f.agent.steps = [][]scriptedRouterCall{
		{{tool: "router_start_runflow", args: map[string]any{"reason": "并行核实", "graph": questionJourneyGraph()}}},
		{answer("node-a")}, {answer("node-b")}, {{tool: "router_ask_user", args: map[string]any{"question": "请选择发布策略", "options": []any{"A", "B"}}}}, {answer("node-c")}}
	check := func(n int) {
		t.Helper()
		d := waitQuestionJourneyDecisionCount(t, f, n)
		waitRouterLaneIdle(t, f.router, "task-1", true)
		if d.Status != RouterDecisionApplied || len(d.Actions) != 1 {
			t.Fatal(questionJourneyDecisionFailure(d))
		}
	}
	if _, _, err := f.activity.CreateUserActivity(ctx, "task-1", "按 make build 和 make test 执行，发布策略待定", CommentWorkflowChoiceEmpty, nil); err != nil {
		t.Fatal(err)
	}
	check(1)
	waitForCondition(t, func() bool { return len(f.runs(t)) == 1 })
	runID := f.runs(t)[0].ID
	waiting := latestRunflowNodeByNode(waitQuestionJourneyRunflowNodes(t, f, runID, func(rows []RunflowNode) bool {
		if len(rows) != 3 {
			return false
		}
		for _, n := range rows {
			if n.Status != RunflowNodePending {
				return false
			}
		}
		return true
	}))
	cards := NewActivityStore(f.store.db)
	for i, id := range []string{"node-a", "node-b", "node-c"} {
		n := waiting[id]
		if n.Output["question"] != qs[id] {
			t.Fatalf("missing question %s: %v", id, n.Output)
		}
		if _, err := f.svc.AppendWorkerRequestEvent(ctx, f.rootID, "task-1", runID, "", WorkerRequestPayload{WorkerSessionKey: n.SessionKey, RunflowNodeID: n.ID, RequestedAction: "ask_user", Reason: qs[id], Params: map[string]any{"question": qs[id]}}); err != nil {
			t.Fatal(err)
		}
		check(i + 2)
		if prompt, _ := f.agent.lastPrompt(); !strings.Contains(prompt, qs[id]) {
			t.Fatalf("Router did not receive %s", id)
		}
		openAsks, err := openRouterQuestionAsks(t, f, "task-1")
		if err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			if len(openAsks) != 0 {
				t.Fatal("unexpected user question")
			}
			continue
		}
		if len(openAsks) != 1 || len(openAsks[0].Questions) == 0 || !strings.Contains(openAsks[0].Questions[0].Question, "请选择发布策略") {
			t.Fatalf("router asks: %v", openAsks)
		}
		if _, _, err := f.activity.AnswerQuestionCard(ctx, "task-1", openAsks[0].ID, map[string]string{"q_0": "A"}); err != nil {
			t.Fatal(err)
		}
		check(5)
	}
	final := latestRunflowNodeByNode(waitQuestionJourneyRunflowNodes(t, f, runID, func(rows []RunflowNode) bool {
		for _, n := range latestRunflowNodeByNode(rows) {
			if n.Status != RunflowNodeSuccess {
				return false
			}
		}
		return true
	}))
	for id, body := range answers {
		prompt := r.promptAt(id, 1)
		if strings.Contains(prompt, "## Router 答复（非用户授权）") != (id != "node-c") {
			t.Errorf("incorrect answer identity for %s", id)
		}
		for other, otherBody := range answers {
			if other != id && strings.Contains(prompt, "\n"+otherBody+"\n") {
				t.Errorf("answer for %s sent to %s", other, id)
			}
		}
		if r.attemptsFor(id) != 2 || final[id].SessionKey != waiting[id].SessionKey || waiting[id].SessionKey == "" || !strings.Contains(r.promptAt(id, 1), body) {
			t.Errorf("answer not delivered to %s", id)
		}
	}
	// 全程只有一条 Router 提问待办且已收口；提问不写活动行。
	allAsks, err := NewPendingAskStore(f.store.db).ListPendingAsks(ctx, PendingAskFilter{
		TaskID: "task-1", Kind: PendingAskKindQuestion, Source: PendingAskSourceRouter,
	})
	if err != nil || len(allAsks) != 1 || allAsks[0].Status != PendingAskStatusDelivered {
		t.Fatalf("expected exactly one delivered router ask: %v %+v", err, allAsks)
	}
	openAsks, err := openRouterQuestionAsks(t, f, "task-1")
	if err != nil || len(openAsks) != 0 {
		t.Fatalf("expected no open router asks: %v", err)
	}
	all, err := cards.ListIncludingHidden(ctx, "task-1")
	if err != nil || countActivityType(all, ActivityTypeQuestion) != 0 {
		t.Fatalf("expected no question activity rows: %v", err)
	}
}
