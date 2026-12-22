package kanban

import (
	"context"
	"testing"
	"time"
)

func TestTaskConversation(t *testing.T) {
	ctx := context.Background()
	store, _, d, _ := answerDecisionFixture(t, "task-conv", "run-conv", "dec-conv")
	insertUserMessageDecision(t, store, d.TaskID, d.RootID, "msg-real", "用户原文", time.Now().Add(-time.Minute))
	env := &routerToolEnv{brief: &SituationBrief{}, collector: newRouterTurnCollector(RouterConfig{})}
	if _, err := env.sayTool().Handler(ctx, []byte(`{"body":"公开回复"}`)); err != nil {
		t.Fatal(err)
	}
	d.Actions = env.collector.snapshot()
	d.TriggerKind = RouterTriggerTurnSettled
	d.Status = RouterDecisionApplied
	d.BriefJSON = `{"trigger":{"user_message":{"id":"msg-real","body":"内部提示"}}}`
	d.CreatedAt = time.Now()
	rs := NewRouterStore(store.db)
	if err := rs.InsertDecision(ctx, d); err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		turns, err := store.taskConversation(ctx, d.TaskID, 0, 100)
		if err != nil || len(turns) != want || turns[0].Text != "用户原文" || turns[0].Role != "user" {
			t.Fatalf("%+v %v", turns, err)
		}
		if want == 2 && (turns[1].Text != "公开回复" || turns[1].Role != "assistant") {
			t.Fatal(turns)
		}
	}
	check(2)
	if err := rs.MarkDecisionStatus(ctx, d.ID, RouterDecisionFailed, "failed"); err != nil {
		t.Fatal(err)
	}
	check(1)
	d.ID, d.TurnID = "dec-private", "turn-private"
	d.Actions, _, _ = synthesizeActions(nil, "不公开的最终文本")
	if err := rs.InsertDecision(ctx, d); err != nil {
		t.Fatal(err)
	}
	check(1)
}

func TestSyntheticSayDoesNotPublishTaskSummary(t *testing.T) {
	ctx := context.Background()
	store, activity, d, _ := answerDecisionFixture(t, "task-private", "run-private", "dec-private")
	d.TriggerKind = RouterTriggerTurnSettled
	d.Actions, _, _ = synthesizeActions(nil, "内部调度说明")
	d.Actions[0].Purpose = "summary"
	if err := NewRouterStore(store.db).InsertDecision(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := activity.ApplyRouteActions(ctx, d); err != nil {
		t.Fatal(err)
	}
	task, err := store.GetTask(ctx, d.TaskID)
	if err != nil || task.ResultSummary == "内部调度说明" {
		t.Fatalf("summary=%q err=%v", task.ResultSummary, err)
	}
}

func TestConversationExplicitWarning(t *testing.T) {
	env := &routerToolEnv{brief: &SituationBrief{}, collector: newRouterTurnCollector(RouterConfig{})}
	if _, err := env.sayTool().Handler(context.Background(), []byte(`{"severity":"warning","body":"需要核实"}`)); err != nil {
		t.Fatal(err)
	}
	d := &RouterDecision{Actions: env.collector.snapshot()}
	turns := appendPublicReplies(nil, d, TaskCompletion{})
	if len(turns) != 1 || turns[0].Text != "需要核实" {
		t.Fatal(turns)
	}
}
