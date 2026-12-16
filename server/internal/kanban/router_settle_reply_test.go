package kanban

// settle_direct_reply 的针对性测试：Router 把卡在 pending/running 的直连回复
// 收口掉，不重开一轮。
//
// 钉住的核心事实：
//   - 没有来源留言的回合也能用（completion_blocked 正是它该出现的回合，而
//     retry_direct 要求有来源留言 + 直连监管块，那里两样都没有）。
//   - 只结算本任务里还活着的 agent 回复；已经结算过的不再动（决策会重放）。
//   - 不能与 complete_task 同轮：收尾机检是本轮开始时求的值，同轮结算白做。

import (
	"context"
	"strings"
	"testing"
)

func TestSettleDirectReplyAllowedWithoutOriginatingUserActivity(t *testing.T) {
	brief := &SituationBrief{
		Task:    RouterBriefTask{Status: StatusRunning},
		Trigger: RouterBriefTrigger{Kind: RouterTriggerCompletionBlocked},
	}
	err := validateRouterActions(brief,
		[]RouterAction{{Kind: RouterActionSettleDirectReply, NodeRunID: "reply-1", Seq: 0}},
		RouterConfig{}.Normalized())
	if err != nil {
		t.Fatalf("settle without a supervision block rejected: %v", err)
	}
	if !routeActionAllowedWithoutUserActivity(string(RouterTriggerCompletionBlocked), RouterActionSettleDirectReply) {
		t.Fatal("settle must be allowed on turns without an originating user message")
	}
}

func TestSettleDirectReplyNeedsTargetAndCannotShareTurnWithComplete(t *testing.T) {
	brief := &SituationBrief{
		Task:    RouterBriefTask{Status: StatusRunning},
		Trigger: RouterBriefTrigger{Kind: RouterTriggerCompletionBlocked},
	}
	err := validateRouterActions(brief,
		[]RouterAction{{Kind: RouterActionSettleDirectReply, Seq: 0}},
		RouterConfig{}.Normalized())
	if err == nil || !strings.Contains(err.Error(), "activity id") {
		t.Fatalf("missing target err = %v, want it to demand an activity id", err)
	}

	combined := []RouterAction{
		{Kind: RouterActionSettleDirectReply, NodeRunID: "reply-1", Seq: 0},
		{Kind: RouterActionComplete, Summary: "做完了", Seq: 1},
	}
	err = validateRouterActions(brief, combined, RouterConfig{}.Normalized())
	if err == nil || !strings.Contains(err.Error(), "same turn") {
		t.Fatalf("combined err = %v, want the same-turn rejection", err)
	}
}

func TestSettleDirectReplySettlesTheLiveReplyAndLeavesAVisibleRow(t *testing.T) {
	ctx := context.Background()
	f := newDirectCompletionFixture(t)
	f.addActivity(t, TaskActivity{ID: "msg-1", Type: ActivityTypeUserMessage, Body: "看下这个问题"})
	f.addActivity(t, TaskActivity{ID: "reply-1", Type: ActivityTypeAgentReply, Status: ActivityStatusRunning, ReplyToID: "msg-1"})
	acts := NewActivityStore(f.store.db)

	svc, err := f.svc.ActivityServiceForRoot(f.root.ID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	decision := RouterDecision{ID: "dec-settle", TaskID: f.task.ID}
	if err := svc.applyRouteSettleDirectReply(ctx, &decision, f.task, RouterAction{
		Kind: RouterActionSettleDirectReply, NodeRunID: "reply-1", Reason: "会话早就停了", Seq: 0,
	}); err != nil {
		t.Fatalf("applyRouteSettleDirectReply: %v", err)
	}

	reply, err := acts.Get(ctx, "reply-1")
	if err != nil {
		t.Fatalf("Get reply: %v", err)
	}
	if reply.Status != ActivityStatusCancelled {
		t.Fatalf("reply status = %s, want cancelled", reply.Status)
	}
	if alive, err := acts.LiveReplyExists(ctx, f.task.ID); err != nil {
		t.Fatalf("LiveReplyExists: %v", err)
	} else if alive {
		t.Fatal("no_live_reply would still fail after the settle")
	}
	row, err := acts.Get(ctx, "route-settle:dec-settle:0")
	if err != nil {
		t.Fatalf("回执行没落：%v", err)
	}
	if !strings.Contains(row.Body, "会话早就停了") {
		t.Fatalf("回执没说清原因：%q", row.Body)
	}

	// 重放同一动作：行已经结算过，不能再动、也不能报错。
	if err := svc.applyRouteSettleDirectReply(ctx, &decision, f.task, RouterAction{
		Kind: RouterActionSettleDirectReply, NodeRunID: "reply-1", Seq: 0,
	}); err != nil {
		t.Fatalf("replay settle: %v", err)
	}
	again, err := acts.Get(ctx, "reply-1")
	if err != nil {
		t.Fatalf("Get reply: %v", err)
	}
	if again.Status != ActivityStatusCancelled {
		t.Fatalf("replay changed status to %s", again.Status)
	}
}

func TestSettleDirectReplyRejectsForeignOrNonReplyRows(t *testing.T) {
	ctx := context.Background()
	f := newDirectCompletionFixture(t)
	f.addActivity(t, TaskActivity{ID: "msg-1", Type: ActivityTypeUserMessage, Body: "看下这个问题"})
	other := Task{ID: "task-other", RootID: f.root.ID, Status: StatusRunning}
	if _, err := f.store.CreateTask(ctx, other, TaskEvent{ID: "ev-o", TaskID: other.ID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	// 绕过 addActivity（它会把 TaskID 改成当前任务），直接插一条别的任务的回复。
	foreign := &TaskActivity{
		ID: "reply-other", TaskID: other.ID, RootID: f.root.ID,
		Type: ActivityTypeAgentReply, Status: ActivityStatusRunning,
	}
	if err := f.acts.Insert(ctx, foreign); err != nil {
		t.Fatalf("Insert foreign reply: %v", err)
	}

	svc, err := f.svc.ActivityServiceForRoot(f.root.ID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	decision := RouterDecision{ID: "dec-foreign", TaskID: f.task.ID}
	err = svc.applyRouteSettleDirectReply(ctx, &decision, f.task, RouterAction{
		Kind: RouterActionSettleDirectReply, NodeRunID: "reply-other", Seq: 0,
	})
	if err == nil || !strings.Contains(err.Error(), "不属于本任务") {
		t.Fatalf("foreign row err = %v, want the ownership rejection", err)
	}
	// 用户留言不是回复，不能拿它当结算目标。
	err = svc.applyRouteSettleDirectReply(ctx, &decision, f.task, RouterAction{
		Kind: RouterActionSettleDirectReply, NodeRunID: "msg-1", Seq: 0,
	})
	if err == nil || !strings.Contains(err.Error(), "不是 agent 回复") {
		t.Fatalf("non-reply err = %v, want the type rejection", err)
	}
}