package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// G-ZK 续：Router 提问卡自动关卡（#77）。
//
// 主控在对话里直接答复了 Router 的 Ask（普通 user_message），任务据此
// 收口，但卡还停在 waiting_user——直到用户在网页上点了另一个选项才
// 被补关。根因两层：① brief 不结构化暴露待答卡，Router 无从知道有
// 卡开着；② 代答没有 Router 侧入口，普通文本冒充关闭。
//
// 钉子：
// 1. turnBrief 把 open 的 router 提问卡结构化进 brief.PendingQuestion
//    （含 options），Router 看得见再决定关不关。
// 2. router_ask_user 补 answers 分支：answered_by=router 关卡，且
//    与执行动作同轮（关卡后继续推进，不必多等一轮）。
// 3. complete_task 同轮没有关卡动作时 validate 拒绝（卡先关后收口）。
// 4. 外部普通 user_message 派发前，正文覆盖了 open 卡某个 option
//    完整文本时服务端按 user 关卡（与调用方解耦，不做猜测启发）。

// userTurnRetryFixture 式的最简现场：有任务 + 一张 open 的 router 提问卡。
func newPendingQuestionFixture(t *testing.T) *pendingQuestionFixture {
	t.Helper()
	f := newRouterEventFixture(t)
	return &pendingQuestionFixture{routerEventFixture: f}
}

type pendingQuestionFixture struct {
	*routerEventFixture
}

func (f *pendingQuestionFixture) addPendingQuestion(t *testing.T, id, question string, options []string) {
	t.Helper()
	payload, err := routerAskUserQuestionPayload(question, options, "")
	if err != nil {
		t.Fatalf("payload: %v", err)
	}
	act := &TaskActivity{
		ID: id, TaskID: "task-1", Type: ActivityTypeQuestion, Role: "agent",
		Body: question, Status: ActivityStatusWaitingUser, PayloadJSON: payload,
	}
	if err := NewActivityStore(f.store.db).Insert(context.Background(), act); err != nil {
		t.Fatalf("create question: %v", err)
	}
}

// 钉子 1：brief 结构化暴露待答卡。
func TestBriefExposesPendingQuestion(t *testing.T) {
	f := newPendingQuestionFixture(t)
	f.addPendingQuestion(t, "q-77", "诊断节点停滞，你想怎么处理？",
		[]string{"取消该节点，另起只读轻量归因", "暂不取消，继续观察"})

	rs := newRouterService(f.svc, f.root.ID, f.svc.RouterConfig(), f.store)
	brief, err := rs.turnBrief(context.Background(), "task-1",
		RouterTrigger{Kind: RouterTriggerUserMessage, TaskID: "task-1", RootID: f.root.ID, Mode: RouterModeRoute},
		f.svc.RouterConfig())
	if err != nil {
		t.Fatalf("turnBrief: %v", err)
	}
	pq := brief.PendingQuestion
	if pq == nil {
		t.Fatal("brief.PendingQuestion = nil, want pending router question")
	}
	if pq.ActivityID != "q-77" {
		t.Fatalf("pending question id = %q, want q-77", pq.ActivityID)
	}
	if labels := pq.Options["q_0"]; len(labels) != 2 || labels[0] != "取消该节点，另起只读轻量归因" {
		t.Fatalf("pending question options = %v", pq.Options)
	}
}

// 钉子 3：有 open 卡时 complete_task 同轮无 router 关卡动作 → validate 拒。
func TestCompleteTaskBlockedByPendingQuestion(t *testing.T) {
	brief := &SituationBrief{
		Trigger:         RouterBriefTrigger{Kind: RouterTriggerUserMessage},
		PendingQuestion: &RouterBriefPendingQuestion{ActivityID: "q-77", Question: "怎么处理？"},
	}
	cfg := RouterConfig{}.Normalized()
	actions := []RouterAction{
		{Kind: RouterActionComplete, Seq: 0, Summary: "做完了"},
	}
	if err := validateRouterActions(brief, actions, cfg); err == nil {
		t.Fatal("complete_task with pending question must be rejected")
	}
	// 同轮带关卡动作（ask_user + answers）则放行。
	actions = []RouterAction{
		{Kind: RouterActionAskUser, Seq: 0, Answers: map[string]string{"q_0": "暂不取消，继续观察"}, AnsweredCardID: "q-77"},
		{Kind: RouterActionComplete, Seq: 1, Summary: "做完了"},
	}
	if err := validateRouterActions(brief, actions, cfg); err != nil {
		t.Fatalf("complete_task with same-turn answer must pass: %v", err)
	}
}

// 钉子 2：Router 代答关卡且同轮继续执行（一次决策里关卡 + 开工）。
func TestRouterAnswersPendingQuestionAndContinues(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	// 开一张 open 的 router 提问卡。
	payload, err := routerAskUserQuestionPayload("节点疑似停滞，怎么处理？",
		[]string{"取消节点，但暂不另起", "暂不取消，先排查"}, "")
	if err != nil {
		t.Fatalf("payload: %v", err)
	}
	q := &TaskActivity{
		ID: "q-77x", TaskID: "task-1", Type: ActivityTypeQuestion, Role: "agent",
		Body: "节点疑似停滞，怎么处理？", Status: ActivityStatusWaitingUser, PayloadJSON: payload,
	}
	if err := NewActivityStore(f.store.db).Insert(ctx, q); err != nil {
		t.Fatalf("create question: %v", err)
	}

	// Router 一轮：先关卡代答，再 message_agent 继续推进。
	f.agent.calls = append([]scriptedRouterCall{
		{tool: "router_ask_user", args: map[string]any{
			"answers": map[string]any{"q_0": "暂不取消，先排查"}}},
		{tool: "router_message_agent", args: map[string]any{"body": "按代答收口"}},
	}, f.agent.calls...)
	_, _, err = f.activity.CreateUserActivity(ctx, "task-1", "继续", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	// 代答 + message_agent 会再触发一轮 Router（第二条决策），不能用 fixture
	// 默认的「恰好 1 条」等待；关卡完成本身就是这一轮 applied 的证据。
	waitForCondition(t, func() bool {
		card, err := NewActivityStore(f.store.db).Get(ctx, "q-77x")
		return err == nil && card.Status == ActivityStatusCompleted
	})

	card := reloadTestActivity(t, f.store, "q-77x")
	if card.Status != ActivityStatusCompleted {
		t.Fatalf("card status = %q, want completed", card.Status)
	}
	if !strings.Contains(card.PayloadJSON, `"answered_by":"router"`) {
		t.Fatalf("answered_by must be router: %s", card.PayloadJSON)
	}
}

// 钉子 4：外部普通留言正文覆盖 open 卡 option 完整文本 → 服务端按 user 关卡。
func TestPlainUserMessageCoveringOptionClosesCard(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()
	payload, err := routerAskUserQuestionPayload("节点疑似停滞，你想怎么处理？",
		[]string{"取消节点，但暂不另起", "暂不取消，先排查"}, "")
	if err != nil {
		t.Fatalf("payload: %v", err)
	}
	q := &TaskActivity{
		ID: "q-77y", TaskID: "task-1", Type: ActivityTypeQuestion, Role: "agent",
		Body: "节点疑似停滞，你想怎么处理？", Status: ActivityStatusWaitingUser, PayloadJSON: payload,
	}
	if err := NewActivityStore(f.store.db).Insert(ctx, q); err != nil {
		t.Fatalf("create question: %v", err)
	}
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_message_user", args: map[string]any{"body": "收到，按暂不取消收口"}},
	}

	// 主控的普通文本答复（#77 原样形态）。
	body := "直接答复 Router ask：选择「暂不取消，先排查」——节点已自行跑完，无需取消。"
	if _, _, err := f.activity.CreateUserActivity(ctx, "task-1", body, CommentWorkflowChoiceEmpty, nil); err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	// 关卡发生在派发前同步：此刻卡应已 completed，不必等 Router 回合。
	card := reloadTestActivity(t, f.store, "q-77y")
	if card.Status != ActivityStatusCompleted {
		t.Fatalf("card status = %q, want completed（普通留言覆盖 option 应关卡）", card.Status)
	}
	if !strings.Contains(card.PayloadJSON, `"answered_by":"user"`) {
		t.Fatalf("answered_by must be user: %s", card.PayloadJSON)
	}
	// 兜底关卡绑定的答复会再触发一轮 Router（第二条决策），故不能用
	// fixture 默认的"恰好 1 条"等待；等第一条 applied 即可。
	waitForCondition(t, func() bool {
		decisions, err := NewRouterStore(f.store.db).ListDecisions(context.Background(), "task-1", 10, time.Time{})
		if err != nil || len(decisions) == 0 {
			return false
		}
		return decisions[0].Status == RouterDecisionApplied
	})
}
