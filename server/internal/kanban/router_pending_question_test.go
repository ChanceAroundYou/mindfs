package kanban

import (
	"context"
	"errors"
	"testing"
)

// Router 提问的待办投影与自答守卫。
//
// 钉子：
// 1. brief 从 pending_asks（source=router）结构化暴露仍开着的提问（含选项）。
// 2. Router 不能回答自己的提问；答案只由用户提交。
// 3. 有未回答提问时 complete_task 被拒，不能把问题悬空在终态任务里。
// 4. 普通 user_message 提到某个选项不等于提交回答。

type pendingQuestionFixture struct {
	*routeFixture
}

func newPendingQuestionFixture(t *testing.T) *pendingQuestionFixture {
	t.Helper()
	return &pendingQuestionFixture{routeFixture: newRouteFixture(t, RouterModeRoute)}
}

func (f *pendingQuestionFixture) addPendingQuestion(t *testing.T, id, question string, options []string) PendingAsk {
	t.Helper()
	askOptions := make([]PendingAskOption, 0, len(options))
	for i, label := range options {
		askOptions = append(askOptions, PendingAskOption{ID: "o_" + string(rune('a'+i)), Label: label})
	}
	ask, err := NewPendingAskStore(f.store.db).CreatePendingAsk(context.Background(), PendingAskCreate{
		ID:         id,
		TaskID:     "task-1",
		Source:     PendingAskSourceRouter,
		Kind:       PendingAskKindQuestion,
		SessionKey: RouterQuestionPendingAskSession("task-1"),
		Questions: []PendingAskQuestion{{
			ID:       "q_0",
			Question: question,
			Options:  askOptions,
		}},
	})
	if err != nil {
		t.Fatalf("create pending question: %v", err)
	}
	return ask
}

func TestBriefExposesPendingQuestion(t *testing.T) {
	f := newPendingQuestionFixture(t)
	ask := f.addPendingQuestion(t, "ask-77", "诊断节点停滞，你想怎么处理？",
		[]string{"取消该节点，另起只读轻量归因", "暂不取消，继续观察"})

	rs := newRouterService(f.svc, f.rootID, f.svc.RouterConfig(), f.store)
	brief, err := rs.turnBrief(context.Background(), "task-1",
		RouterTrigger{Kind: RouterTriggerUserMessage, TaskID: "task-1", RootID: f.rootID, Mode: RouterModeRoute},
		f.svc.RouterConfig())
	if err != nil {
		t.Fatalf("turnBrief: %v", err)
	}
	pq := brief.PendingQuestion
	if pq == nil {
		t.Fatal("brief.PendingQuestion = nil, want pending router question")
	}
	if pq.AskID != ask.ID {
		t.Fatalf("pending question id = %q, want %s", pq.AskID, ask.ID)
	}
	if labels := pq.Options["q_0"]; len(labels) != 2 || labels[0] != "取消该节点，另起只读轻量归因" {
		t.Fatalf("pending question options = %v", pq.Options)
	}
}

func TestCompleteTaskBlockedByPendingQuestion(t *testing.T) {
	brief := &SituationBrief{
		Trigger:         RouterBriefTrigger{Kind: RouterTriggerUserMessage},
		PendingQuestion: &RouterBriefPendingQuestion{AskID: "ask-77", Question: "怎么处理？"},
	}
	cfg := RouterConfig{}.Normalized()
	actions := []RouterAction{
		{Kind: RouterActionComplete, Seq: 0, Summary: "做完了"},
	}
	if err := validateRouterActions(brief, actions, cfg); err == nil {
		t.Fatal("complete_task with pending question must be rejected")
	}
	actions = []RouterAction{
		{Kind: RouterActionAskUser, Seq: 0, Answers: map[string]string{"q_0": "暂不取消，继续观察"}},
		{Kind: RouterActionComplete, Seq: 1, Summary: "做完了"},
	}
	if err := validateRouterActions(brief, actions, cfg); err == nil {
		t.Fatal("ask_user with answers must be rejected; only the user answers")
	}
}

func TestRouterCannotAnswerOwnPendingQuestion(t *testing.T) {
	f := newPendingQuestionFixture(t)
	ask := f.addPendingQuestion(t, "ask-78", "节点疑似停滞，你想怎么处理？",
		[]string{"取消节点，但暂不另起", "暂不取消，先排查"})

	_, _, err := f.activity.AnswerQuestionCardWithSource(context.Background(), "task-1",
		ask.ID, map[string]string{"q_0": "暂不取消，先排查"}, QuestionAnswerSourceRouter)
	if !errors.Is(err, ErrPendingAskUnauthorized) {
		t.Fatalf("router self-answer err = %v, want ErrPendingAskUnauthorized", err)
	}
	current, err := NewPendingAskStore(f.store.db).GetPendingAsk(context.Background(), ask.ID)
	if err != nil {
		t.Fatalf("get ask: %v", err)
	}
	if current.Status != PendingAskStatusPending {
		t.Fatalf("ask status after router self-answer = %q, want pending", current.Status)
	}
}

func TestPlainUserMessageCoveringOptionLeavesCardOpen(t *testing.T) {
	f := newPendingQuestionFixture(t)
	ask := f.addPendingQuestion(t, "ask-79", "节点疑似停滞，你想怎么处理？",
		[]string{"取消节点，但暂不另起", "暂不取消，先排查"})
	ctx := context.Background()
	// 主控的普通文本答复（#77 原样形态）。
	body := "直接答复 Router ask：选择「暂不取消，先排查」——节点已自行跑完，无需取消。"
	if _, _, err := f.activity.CreateUserActivity(ctx, "task-1", body, CommentWorkflowChoiceEmpty, nil); err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	current, err := NewPendingAskStore(f.store.db).GetPendingAsk(ctx, ask.ID)
	if err != nil {
		t.Fatalf("get ask: %v", err)
	}
	if current.Status != PendingAskStatusPending {
		t.Fatalf("ask status after plain message = %q, want pending", current.Status)
	}
}
