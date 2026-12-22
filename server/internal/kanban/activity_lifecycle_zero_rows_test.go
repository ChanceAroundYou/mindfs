package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 对话式回合的零活动行回归：留言 → Router 提问 → 用户回答 → Router 沉默收尾。
//
// 新运行时的对话真值是 message_queue + Router 会话转录，提问真值是
// pending_asks；整条链路不允许再往 task_activities 添行。全生命周期覆盖到
// 提问派发、回答投递与角标派生（RouterAsk 徽章从 pending_asks 推导），
// 是 G-WTQ 迁移方向上可独立成立的强断言。
func TestConversationLifecycleLeavesNoActivityRows(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_ask_user",
		args: map[string]any{"question": "先做哪个？", "options": []any{"A", "B"}},
	}}
	f.agent.steps = [][]scriptedRouterCall{
		f.agent.calls, // 第 1 回合：提问
		{{tool: "router_stay_silent", args: map[string]any{"reason": "答案已收到，无需回复"}}}, // 第 2 回合：沉默收尾
	}
	activities := NewActivityStore(f.store.db)
	assertNoActivityRows := func(stage string) {
		t.Helper()
		rows, err := activities.ListIncludingHidden(ctx, "task-1")
		if err != nil {
			t.Fatalf("%s: list activities: %v", stage, err)
		}
		if len(rows) != 0 {
			t.Fatalf("%s: task_activities rows = %+v, want 0", stage, rows)
		}
	}
	assertNoActivityRows("before any message")

	// 1) 留言进 message_queue，触发 Router 回合。
	if _, _, err := f.activity.PostTaskMessage(ctx, TaskMessageInput{
		RootID: f.rootID, TaskID: "task-1", Body: "帮我排个优先级",
	}); err != nil {
		t.Fatalf("PostTaskMessage: %v", err)
	}
	f.waitDecision(t, RouterDecisionApplied)
	assertNoActivityRows("after router question turn")

	// 2) 提问真值是 pending_asks；角标由 pending_asks 派生。
	asks, err := openRouterQuestionAsks(t, f, "task-1")
	if err != nil {
		t.Fatalf("open router asks: %v", err)
	}
	if len(asks) != 1 {
		t.Fatalf("open router asks = %d, want exactly 1", len(asks))
	}
	ask := asks[0]
	tasks, err := f.store.ListTasks(ctx, ListTasksOptions{})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(tasks) == 0 || tasks[0].RouterAsk == nil || tasks[0].RouterAsk.Count != 1 {
		t.Fatalf("router_ask badge = %+v, want exactly 1 open ask", tasks[0].RouterAsk)
	}
	if tasks[0].RouterAsk.Question != "先做哪个？" {
		t.Fatalf("router_ask question = %q, want 先做哪个？", tasks[0].RouterAsk.Question)
	}

	// 3) 用户回答：待办关闭为 delivered，回答作为普通消息进队列。
	if _, _, err := f.activity.AnswerQuestionCardWithSource(ctx, "task-1", ask.ID,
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

	// 4) 回答触发的第 2 回合：Router 收到回答并选择沉默，全程不落活动行。
	waitForCondition(t, func() bool {
		decisions, err := NewRouterStore(f.store.db).ListDecisions(ctx, "task-1", 10, time.Time{})
		// ListDecisions 按 created_at DESC 排：最新一条在 [0]。
		return err == nil && len(decisions) >= 2 && decisions[0].Status == RouterDecisionApplied
	})
	assertNoActivityRows("after answer turn")
	tasks, err = f.store.ListTasks(ctx, ListTasksOptions{})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(tasks) != 0 && tasks[0].RouterAsk != nil {
		t.Fatalf("router_ask badge = %+v after answer, want cleared", tasks[0].RouterAsk)
	}
	prompt, ok := f.agent.lastPrompt()
	if !ok || !strings.Contains(prompt, "先做哪个？") {
		t.Fatalf("answer turn prompt missing question: %q (ok=%v)", prompt, ok)
	}

	// 5. Router 声明收尾。对话真值已退役（留言在队列、问答在 PendingAsk、回复在
	// 会话转录），机检不能再因为「读不到活动行」把这次声明推去只读复核 —— 收尾
	// 之后整条链仍然零活动行。
	f.agent.steps = append(f.agent.steps, []scriptedRouterCall{
		{tool: "router_complete_task", args: map[string]any{
			"summary": "问题已澄清，用户选定方向后按问答结论执行完毕。",
			"reason":  "没有未答提问，也没有待投递留言。",
		}},
	})
	if _, _, err := f.activity.PostTaskMessage(ctx, TaskMessageInput{
		RootID: f.rootID, TaskID: "task-1", Body: "可以收尾了。",
	}); err != nil {
		t.Fatalf("PostTaskMessage(completion): %v", err)
	}
	waitForCondition(t, func() bool {
		decisions, err := NewRouterStore(f.store.db).ListDecisions(ctx, "task-1", 10, time.Time{})
		return err == nil && len(decisions) >= 3 && decisions[0].Status == RouterDecisionApplied
	})
	assertNoActivityRows("after completion turn")

	tasks, err = f.store.ListTasks(ctx, ListTasksOptions{})
	if err != nil {
		t.Fatalf("ListTasks after completion: %v", err)
	}
	if len(tasks) == 0 {
		t.Fatal("task disappeared after completion")
	}
	if tasks[0].Status != StatusSuccess {
		comp, _, _ := f.store.GetTaskCompletion(ctx, "task-1")
		t.Fatalf("task status = %q after completion, want success：机检应直接收尾，不是转复核兜底（completion=%+v report=%s）", tasks[0].Status, comp, comp.ReportJSON)
	}
}
