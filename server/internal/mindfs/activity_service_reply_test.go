package mindfs

import (
	"context"
	"testing"
	"time"
)

// askReplyHarness 是「任务停在一条 Router 提问上」的最小现场。新运行时的真值是
// 一条 Router 提问待办（pending_asks，source=router）。
type askReplyHarness struct {
	f        *routeFixture
	task     Task
	question *TaskActivity // 迁移期旧形态提问卡（仅旧路径用例携带）
	ask      PendingAsk    // 新运行时真值
}

func newAskHarness(t *testing.T) *askReplyHarness {
	t.Helper()
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_ask_user",
		args: map[string]any{"question": "先做哪个？", "options": []any{"A", "B"}},
	}}
	ctx := context.Background()
	_, _, err := f.activity.CreateUserActivity(ctx, "task-1", "帮我排个优先级", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	f.waitDecision(t, RouterDecisionApplied)
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	asks, err := openRouterQuestionAsks(t, f, "task-1")
	if err != nil {
		t.Fatalf("open router asks: %v", err)
	}
	if len(asks) != 1 {
		t.Fatalf("open router asks = %d, want exactly 1", len(asks))
	}
	return &askReplyHarness{f: f, task: task, ask: asks[0]}
}

// newAskHarnessWithLegacyCard 额外补一张迁移期旧形态的提问活动卡（活动行主键为
// ID），让旧路径的回退兼容也有现场可跑。
func newAskHarnessWithLegacyCard(t *testing.T) *askReplyHarness {
	t.Helper()
	h := newAskHarness(t)
	legacy := &TaskActivity{
		ID: "act-legacy-question", TaskID: h.task.ID, RootID: h.f.rootID,
		Type: ActivityTypeQuestion, Role: RoleAgent, Body: "先做哪个？",
		Status:      ActivityStatusWaitingUser,
		PayloadJSON: `{"source":"router","header":"需要你拍板","questions":[{"question":"先做哪个？","header":"需要你拍板","options":[{"label":"A"},{"label":"B"}]}]}`,
		CreatedAt:   time.Now().UTC(),
	}
	if err := NewActivityStore(h.f.store.db).Insert(context.Background(), legacy); err != nil {
		t.Fatalf("insert legacy question card: %v", err)
	}
	h.question = legacy
	return h
}

// openRouterQuestionAsks 列出任务里仍开着的 Router 提问待办（新运行时真值）。
func openRouterQuestionAsks(t *testing.T, f *routeFixture, taskID string) ([]PendingAsk, error) {
	t.Helper()
	return NewPendingAskStore(f.store.db).ListOpenPendingAsks(context.Background(), PendingAskFilter{
		TaskID: taskID, Kind: PendingAskKindQuestion, Source: PendingAskSourceRouter,
	})
}
