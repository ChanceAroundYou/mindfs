package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRouterStartupRecoveryFailsInterruptedApply(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	routerStore := NewRouterStore(store.db)
	activities := NewActivityStore(store.db)
	placeholder := &TaskActivity{
		ID: "ph-interrupted", TaskID: "task-1", RootID: root.ID,
		Type: ActivityTypeAgentReply, Author: "agent", Role: RoleAgent,
		Status: ActivityStatusPending,
	}
	if _, err := activities.InsertOrIgnore(ctx, placeholder); err != nil {
		t.Fatalf("InsertOrIgnore placeholder: %v", err)
	}
	decision := &RouterDecision{
		ID: "dec-interrupted", TaskID: "task-1", RootID: root.ID, TurnID: "turn-interrupted",
		PlaceholderActivityID: placeholder.ID,
		Status:                RouterDecisionApplying,
	}
	if err := routerStore.InsertDecision(ctx, decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, IdleClose: time.Hour})
	router := svc.RouterServiceForRoot(root.ID)
	if router == nil {
		t.Fatal("route mode must create a router lane")
	}
	t.Cleanup(router.Close)
	got, err := routerStore.GetDecision(ctx, decision.ID)
	if err != nil {
		t.Fatalf("GetDecision: %v", err)
	}
	if got.Status != RouterDecisionFailed || !strings.Contains(got.Error, "interrupted") {
		t.Fatalf("interrupted decision = status %q error %q", got.Status, got.Error)
	}
	// 恢复不能只改决策行：用户那次留言的占位回复必须收口为失败，并留下
	// 明确的系统提示；绝不另起 Worker Run。
	var failedAct *TaskActivity
	waitForCondition(t, func() bool {
		act, err := activities.Get(ctx, placeholder.ID)
		if err != nil {
			return false
		}
		failedAct = act
		return act.Status == ActivityStatusFailed
	})
	if !strings.Contains(failedAct.Summary, "interrupted") {
		t.Fatalf("recovered placeholder summary = %q, want interrupted reason", failedAct.Summary)
	}
	var notice *TaskActivity
	waitForCondition(t, func() bool {
		all, err := activities.ListIncludingHidden(ctx, "task-1")
		if err != nil {
			return false
		}
		for _, act := range all {
			if act.ID == "router-turn-failed:"+decision.ID {
				notice = act
				return true
			}
		}
		return false
	})
	if notice.Type != ActivityTypeAttention || notice.Role != "system" {
		t.Fatalf("recovery notice = type %q role %q, want system attention row", notice.Type, notice.Role)
	}
	for _, want := range []string{"没有自动改走 Worker", "interrupted"} {
		if !strings.Contains(notice.Body, want) {
			t.Fatalf("recovery notice body = %q, missing %q", notice.Body, want)
		}
	}
	var runCount int
	if err := store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM runflows WHERE task_id = ?`, "task-1").Scan(&runCount); err != nil {
		t.Fatalf("count runflows: %v", err)
	}
	if runCount != 0 {
		t.Fatalf("startup recovery created %d workflow runs, want 0 (no Worker fallback)", runCount)
	}
}

func TestRouterClaimAppliedSeqIsCompareAndSwap(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	routerStore := NewRouterStore(store.db)
	if err := routerStore.InsertDecision(ctx, &RouterDecision{
		ID: "dec-cas", TaskID: "task-1", RootID: root.ID, TurnID: "turn-cas",
		Status: RouterDecisionApplying,
	}); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	ok, err := routerStore.ClaimAppliedSeq(ctx, "dec-cas", 0)
	if err != nil || !ok {
		t.Fatalf("first claim = %v err=%v", ok, err)
	}
	ok, err = routerStore.ClaimAppliedSeq(ctx, "dec-cas", 0)
	if err != nil || ok {
		t.Fatalf("second claim of the same seq = %v err=%v, want false", ok, err)
	}
	ok, err = routerStore.ClaimAppliedSeq(ctx, "dec-cas", 1)
	if err != nil || !ok {
		t.Fatalf("claim next seq = %v err=%v", ok, err)
	}
	got, err := routerStore.GetDecision(ctx, "dec-cas")
	if err != nil {
		t.Fatalf("GetDecision: %v", err)
	}
	if got.AppliedSeq != 2 {
		t.Fatalf("applied_seq = %d, want 2", got.AppliedSeq)
	}
}

// 回归：模型把 router_stay_silent 和内置转交（start_runflow 不带 workflow_id）同轮调用时，整轮不能被拒。
//
// 现场（2026-11-26 task_d404e3fb7465e26e，01:34/02:42/03:56 三次）：路由器想
// 「转交给主会话、但不另写一句用户回复」，于是同时调用 message_agent 与 silent。
// 旧规则判定 `silent must be the only action`，整轮 rejected —— 转交被丢，worker
// 根本没收到留言，提问更无从发起。归一后 silent 被丢弃，message_agent 正常落地。
func TestRouterRouteMessageAgentWithSilentStillApplies(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_start_runflow", args: map[string]any{"body": "按已选方案继续", "reason": "继续干活"}},
		{tool: "router_stay_silent", args: map[string]any{"reason": "转交后不另写回复"}},
	}
	ctx := context.Background()

	_, _, err := f.activity.CreateUserActivity(ctx, "task-1", "继续", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	decision := f.waitDecision(t, RouterDecisionApplied)
	if got := actionKinds(decision.Actions); len(got) != 1 || got[0] != RouterActionMessageAgent {
		t.Fatalf("applied actions = %v, want only message_agent", got)
	}
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatalf("WaitActivityTurnsIdle: %v", err)
	}
	runs := f.runs(t)
	if len(runs) != 1 || runs[0].WorkflowID != WorkflowBuiltInID {
		t.Fatalf("silent must not swallow the message_agent round: %d built-in runs", len(runs))
	}
	if got := runs[0].Graph.Nodes[0].Params["prompt"]; got != "按已选方案继续" {
		t.Fatalf("node prompt = %v, want the router's body", got)
	}
}

// 回归：router_message_user + router_stay_silent + router_ask_user 同轮时，提问卡必须落地。
//
// 现场（2026-11-26 task_d404e3fb7465e26e，02:35:36）：路由器想「说结论、问用户、
// 不再补充」，三个工具一起调用，整轮 rejected；路由器下一轮自己都写了「上一轮的
// 提问卡没成功送达」，用户等了 4 分钟才看到问题。归一后只剩 [say, ask_user]。
func TestRouterRouteAskUserWithSilentStillApplies(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_message_user", args: map[string]any{"body": "两个方案都可行，但风险不同。"}},
		{tool: "router_stay_silent", args: map[string]any{"reason": "提问后不另写回复"}},
		{tool: "router_ask_user", args: map[string]any{"question": "走哪个？", "options": []any{"A", "B"}}},
	}
	ctx := context.Background()

	if _, _, err := f.activity.CreateUserActivity(ctx, "task-1", "这个怎么选", CommentWorkflowChoiceEmpty, nil); err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	decision := f.waitDecision(t, RouterDecisionApplied)
	want := []RouterActionKind{RouterActionSay, RouterActionAskUser}
	if got := actionKinds(decision.Actions); len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("applied actions = %v, want %v", got, want)
	}
	// task_activities 退役后：say 正文只落决策动作；提问只落一条 Router 提问
	// 待办，历史表不再多任何回复行。
	if len(decision.Actions) != 2 || !strings.Contains(decision.Actions[0].Body, "两个方案都可行") {
		t.Fatalf("say body = %+v, want the leading conclusion", decision.Actions)
	}
	assertNoDecisionReplyRows(t, f.store, "task-1", decision.ID)
	all, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	if got := countActivityType(all, ActivityTypeQuestion); got != 0 {
		t.Fatalf("question activity rows = %d, want 0; ask must live only in pending_asks", got)
	}
	asks, err := openRouterQuestionAsks(t, f, "task-1")
	if err != nil {
		t.Fatalf("open router asks: %v", err)
	}
	if len(asks) != 1 || len(asks[0].Questions) == 0 ||
		!strings.Contains(asks[0].Questions[0].Question, "走哪个？") {
		t.Fatalf("router asks = %+v, want the single ask about 走哪个？", asks)
	}
}
