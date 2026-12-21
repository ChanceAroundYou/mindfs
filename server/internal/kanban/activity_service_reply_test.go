package kanban

import (
	"context"
	"encoding/json"
	"errors"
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
		Status: ActivityStatusWaitingUser,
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

// answerQuestion 模拟「网页上已经答过这张卡」：提问卡收成 completed 并带答案。
func (h *askReplyHarness) answerQuestion(t *testing.T) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"answers": map[string]any{h.question.ID: "A"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := NewActivityStore(h.f.store.db).ResolvePrompt(
		context.Background(), h.question.ID, ActivityStatusCompleted, string(payload), nil,
	); err != nil {
		t.Fatalf("ResolvePrompt: %v", err)
	}
}

// 作答回显只是把答案交回 Router 的载体，不是用户可见的对话气泡：提问卡答复后
// 自己已经展示「你的答复：…」，这条留言落库后必须 hidden —— 默认活动流看不到它，
// 但 include_hidden 审计与按 id 派发仍然查得到。
func TestCreateUserReplyHidesEchoFromVisibleStream(t *testing.T) {
	ctx := context.Background()
	h := newAskHarnessWithLegacyCard(t)
	userAct, _, err := h.f.activity.CreateUserReply(ctx, "task-1", "先做 A", h.question.ID)
	if err != nil {
		t.Fatalf("CreateUserReply: %v", err)
	}
	if !userAct.Hidden {
		t.Fatalf("reply echo should be hidden: %+v", userAct)
	}
	store := NewActivityStore(h.f.store.db)
	visible, err := store.List(ctx, "task-1")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, act := range visible {
		if act.ID == userAct.ID {
			t.Fatal("hidden reply echo leaked into the visible activity stream")
		}
	}
	all, err := store.ListIncludingHidden(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	for _, act := range all {
		if act.ID == userAct.ID {
			return
		}
	}
	t.Fatal("hidden reply echo must stay queryable for audit and dispatch")
}

// A card answer must become a real user message bound to the question, and it
// must re-enter the same dispatch path a typed message takes — otherwise the
// answer is recorded but nothing continues.
func TestCreateUserReplyBindsQuestionAndDispatches(t *testing.T) {
	h := newAskHarnessWithLegacyCard(t)
	userAct, agentAct, err := h.f.activity.CreateUserReply(context.Background(), "task-1", "先做 A", h.question.ID)
	if err != nil {
		t.Fatalf("CreateUserReply: %v", err)
	}
	if userAct.ReplyToID != h.question.ID || userAct.Body != "先做 A" {
		t.Fatalf("user = %+v", userAct)
	}
	if agentAct == nil {
		t.Fatal("dispatch did not create a reply")
	}
	h.f.waitDecision(t, RouterDecisionApplied)
}

// The same click delivered twice is one answer: the second call returns the
// activity the first one created instead of adding a second message. Once the
// question is settled (answered in the web UI first), the card is stale and
// must change nothing.
func TestCreateUserReplyIsIdempotentAndRejectsAnsweredQuestion(t *testing.T) {
	ctx := context.Background()
	h := newAskHarnessWithLegacyCard(t)
	first, _, err := h.f.activity.CreateUserReply(ctx, "task-1", "A", h.question.ID)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	second, _, err := h.f.activity.CreateUserReply(ctx, "task-1", "A", h.question.ID)
	if err != nil || second.ID != first.ID {
		t.Fatalf("second = %+v err = %v", second, err)
	}
	h.answerQuestion(t)
	if _, _, err := h.f.activity.CreateUserReply(ctx, "task-1", "B", h.question.ID); !errors.Is(err, ErrQuestionAlreadyAnswered) {
		t.Fatalf("err = %v, want ErrQuestionAlreadyAnswered", err)
	}
}

// A card can outlive the wait it was made for: the question may belong to a
// different task, or not exist at all. Neither may write a message into a task.
func TestCreateUserReplyRejectsUnknownOrForeignQuestion(t *testing.T) {
	ctx := context.Background()
	h := newAskHarnessWithLegacyCard(t)
	if _, _, err := h.f.activity.CreateUserReply(ctx, "task-1", "A", "act_missing"); err == nil {
		t.Fatal("missing question was accepted")
	}
	if _, _, err := h.f.activity.CreateUserReply(ctx, "task-other", "A", h.question.ID); err == nil {
		t.Fatal("question from another task was accepted")
	}
}
