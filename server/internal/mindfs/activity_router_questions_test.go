package mindfs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Router 的 ask_user 在新运行时只落一条 Router 提问待办（pending_asks，
// source=router）：问题正文已在 Router 会话转录里，待办就是「等你回答」的
// 投影，不再写提问活动行。这一组用例钉住三件事：待办的形状、新问取代旧问、
// 作答落成下一条用户留言；迁移期旧提问卡仍由旧路径收口。
func TestRouteAskUserLandsRealQuestionCard(t *testing.T) {
	h := newAskHarness(t)
	if h.ask.Source != PendingAskSourceRouter || h.ask.Kind != PendingAskKindQuestion {
		t.Fatalf("ask = source %q kind %q, want router/question", h.ask.Source, h.ask.Kind)
	}
	if h.ask.Status != PendingAskStatusPending {
		t.Fatalf("ask status = %q, want pending", h.ask.Status)
	}
	if h.ask.TaskID != "task-1" || h.ask.SessionKey != RouterQuestionPendingAskSession("task-1") {
		t.Fatalf("ask task/session = %q %q", h.ask.TaskID, h.ask.SessionKey)
	}
	if len(h.ask.Questions) != 1 || h.ask.Questions[0].Question != "先做哪个？" {
		t.Fatalf("questions = %+v, want the single router question", h.ask.Questions)
	}
	labels := make([]string, 0, len(h.ask.Questions[0].Options))
	for _, opt := range h.ask.Questions[0].Options {
		labels = append(labels, opt.Label)
	}
	if strings.Join(labels, ",") != "A,B" {
		t.Fatalf("options = %v, want A,B as structured options", labels)
	}
	// 新运行时不再为提问写活动行：可见流里没有任何 question 类型的卡。
	all, err := NewActivityStore(h.f.store.db).ListIncludingHidden(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	if got := countActivityType(all, ActivityTypeQuestion); got != 0 {
		t.Fatalf("question activity rows = %d, want 0 (ask must live only in pending_asks)", got)
	}
}

// 新提问落地时必须收口旧的开放 Router 提问：旧问题已不可能被回答，留着用户
// 就会点到过时的问题，而 Router 等的是新问题 —— #104 里问答对不上的形态。
func TestRouteAskUserSupersedesEarlierWaitingCard(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t, RouterModeOff)
	userAct, err := f.activity.QueueUserActivity(ctx, "task-1", "帮我定一下", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("QueueUserActivity: %v", err)
	}
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	firstDecision := &RouterDecision{
		ID: "dec-ask-1", TaskID: "task-1", RootID: f.rootID, TurnID: "msg:1",
		UserActivityID: userAct.ID, TriggerKind: RouterTriggerUserMessage,
	}
	if err := f.activity.applyRouteAskUser(ctx, firstDecision, task, userAct, &routeApplyState{},
		RouterAction{Seq: 0, Kind: RouterActionAskUser, Question: "先做哪个？", Options: []string{"A", "B"}}); err != nil {
		t.Fatalf("applyRouteAskUser(first): %v", err)
	}
	first := openOnlyRouterAsk(t, f, "先做哪个？")
	secondDecision := &RouterDecision{
		ID: "dec-ask-2", TaskID: "task-1", RootID: f.rootID, TurnID: "msg:2",
		UserActivityID: userAct.ID, TriggerKind: RouterTriggerUserMessage,
	}
	if err := f.activity.applyRouteAskUser(ctx, secondDecision, task, userAct, &routeApplyState{},
		RouterAction{Seq: 0, Kind: RouterActionAskUser, Question: "改口了：先做哪个？", Options: []string{"A", "B"}}); err != nil {
		t.Fatalf("applyRouteAskUser(second): %v", err)
	}
	superseded, err := NewPendingAskStore(f.store.db).GetPendingAsk(ctx, first.ID)
	if err != nil {
		t.Fatalf("GetPendingAsk(first): %v", err)
	}
	if superseded.Status != PendingAskStatusCancelled {
		t.Fatalf("superseded ask status = %q, want cancelled", superseded.Status)
	}
	if !strings.Contains(superseded.EndReason, "取代") {
		t.Fatalf("superseded ask end reason = %q, want the reason", superseded.EndReason)
	}
	open := openOnlyRouterAsk(t, f, "改口了")
	if open.ID == first.ID {
		t.Fatal("superseded ask must not stay open")
	}
}

// 作答 = 下一条用户留言（message_queue，幂等键 answer:<askID>）+ 待办收口为
// delivered。Router 读到的必须是普通留言：它不在任何会话里，没有 tool call 可回填。
// 现场用 RouterModeOff（没有 Router 车道）：留言留在队列里可断言正文与幂等。
func TestAnswerQuestionCardDeliversUserMessageAndClosesAsk(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t, RouterModeOff)
	userAct, err := f.activity.QueueUserActivity(ctx, "task-1", "帮我定一下", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("QueueUserActivity: %v", err)
	}
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	decision := &RouterDecision{
		ID: "dec-ask", TaskID: "task-1", RootID: f.rootID, TurnID: "msg:1",
		UserActivityID: userAct.ID, TriggerKind: RouterTriggerUserMessage,
	}
	if err := f.activity.applyRouteAskUser(ctx, decision, task, userAct, &routeApplyState{},
		RouterAction{Seq: 0, Kind: RouterActionAskUser, Question: "先做哪个？", Options: []string{"A", "B"}}); err != nil {
		t.Fatalf("applyRouteAskUser: %v", err)
	}
	ask := openOnlyRouterAsk(t, f, "先做哪个？")

	activitySvc, err := f.svc.ActivityServiceForRoot(f.rootID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	if _, _, err := activitySvc.AnswerQuestionCardWithSource(ctx, "task-1", ask.ID,
		map[string]string{"q_0": "A"}, QuestionAnswerSourceUser); err != nil {
		t.Fatalf("AnswerQuestionCardWithSource: %v", err)
	}
	delivered, err := NewPendingAskStore(f.store.db).GetPendingAsk(ctx, ask.ID)
	if err != nil {
		t.Fatalf("GetPendingAsk: %v", err)
	}
	if delivered.Status != PendingAskStatusDelivered {
		t.Fatalf("ask status = %q, want delivered", delivered.Status)
	}
	if delivered.AnswerClaimedBy != PendingAskActorUser {
		t.Fatalf("answered by = %q, want user", delivered.AnswerClaimedBy)
	}
	if len(delivered.Answer.Values) == 0 {
		t.Fatalf("answer values missing: %+v", delivered.Answer)
	}
	messages, err := activitySvc.TaskMessages(ctx, "task-1", f.rootID, "")
	if err != nil {
		t.Fatalf("TaskMessages: %v", err)
	}
	var answerBody string
	for i := range messages {
		if messages[i].Source == "router-question:"+ask.ID {
			answerBody = messages[i].Body
		}
	}
	if answerBody != "先做哪个？ → A" {
		t.Fatalf("answer message body = %q, want the question paired with the choice", answerBody)
	}
	// 同一份答案再交一次：幂等命中同一条留言，不产生第二条。
	if _, _, err := activitySvc.AnswerQuestionCardWithSource(ctx, "task-1", ask.ID,
		map[string]string{"q_0": "B"}, QuestionAnswerSourceUser); err != nil {
		t.Fatalf("repeat answer: %v", err)
	}
	again, err := activitySvc.TaskMessages(ctx, "task-1", f.rootID, "")
	if err != nil {
		t.Fatalf("TaskMessages after repeat: %v", err)
	}
	count := 0
	for i := range again {
		if again[i].Source == "router-question:"+ask.ID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("answer messages = %d, want exactly 1 (idempotent replay)", count)
	}
}

// 迁移期旧提问活动卡（ID 为活动行主键）不再作答：统一入口只认 pending_asks。
func TestAnswerQuestionCardRejectsLegacyRouterCard(t *testing.T) {
	ctx := context.Background()
	h := newAskHarnessWithLegacyCard(t)
	activities := NewActivityStore(h.f.store.db)
	before, err := activities.ListIncludingHidden(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	if _, _, err := h.f.activity.AnswerQuestionCard(ctx, "task-1", h.question.ID,
		map[string]string{"q_0": "A"}); !errors.Is(err, ErrLegacyQuestionRetired) {
		t.Fatalf("legacy router card answer err = %v, want ErrLegacyQuestionRetired", err)
	}
	if card := reloadTestActivity(t, h.f.store, h.question.ID); card.Status != ActivityStatusWaitingUser {
		t.Fatalf("card status = %q, want waiting_user", card.Status)
	}
	after, err := activities.ListIncludingHidden(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListIncludingHidden after: %v", err)
	}
	if len(after) != len(before) {
		t.Fatalf("legacy card answer created %d activity rows, want 0", len(after)-len(before))
	}
}

func TestAnswerRouterQuestionTextRejectsLegacyCard(t *testing.T) {
	ctx := context.Background()
	h := newAskHarnessWithLegacyCard(t)
	activities := NewActivityStore(h.f.store.db)
	before, err := activities.ListIncludingHidden(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	err = h.f.activity.AnswerRouterQuestionText(ctx, "task-1", h.question.ID, "A", "user")
	if !errors.Is(err, ErrLegacyQuestionRetired) {
		t.Fatalf("legacy external answer err = %v, want ErrLegacyQuestionRetired", err)
	}
	after, err := activities.ListIncludingHidden(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListIncludingHidden after: %v", err)
	}
	if len(after) != len(before) {
		t.Fatalf("legacy external answer created %d activity rows, want 0", len(after)-len(before))
	}
}

// 会话里的提问卡不能走这条路径：答案属于那个会话的 tool call，当成任务留言
// 派发会让等在那里的 Agent 永远收不到结果。
func TestAnswerQuestionCardRejectsSessionBoundCard(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t, RouterModeOff)
	act := &TaskActivity{
		ID: "act-session-question", TaskID: "task-1", RootID: f.rootID,
		Type: ActivityTypeQuestion, Role: RoleAgent, Body: "会话里的提问",
		Status: ActivityStatusWaitingUser, SessionKey: "sess-1", ToolUseID: "tool-1",
		PayloadJSON: `{"questions":[{"question":"选哪个？","options":[{"label":"A"}]}]}`,
		CreatedAt:   time.Now().UTC(),
	}
	if err := NewActivityStore(f.store.db).Insert(ctx, act); err != nil {
		t.Fatalf("insert question: %v", err)
	}
	_, _, err := f.activity.AnswerQuestionCard(ctx, "task-1", act.ID, map[string]string{"q_0": "A"})
	if !errors.Is(err, ErrQuestionSessionBound) {
		t.Fatalf("session card answer err = %v, want ErrQuestionSessionBound", err)
	}
}

// openOnlyRouterAsk 断言任务里恰好一张开放的 Router 提问待办，且正文含 want。
func openOnlyRouterAsk(t *testing.T, f *routeFixture, want string) PendingAsk {
	t.Helper()
	open, err := openRouterQuestionAsks(t, f, "task-1")
	if err != nil {
		t.Fatalf("open router asks: %v", err)
	}
	if len(open) != 1 {
		t.Fatalf("open router asks = %d (%+v), want exactly 1 containing %q", len(open), open, want)
	}
	if len(open[0].Questions) == 0 || !strings.Contains(open[0].Questions[0].Question, want) {
		t.Fatalf("ask question = %+v, want one containing %q", open[0].Questions, want)
	}
	return open[0]
}
