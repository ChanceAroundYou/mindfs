package kanban

import (
	"context"
	"strings"
	"testing"
)

// 批次 2（Scope: G-WP）：Router 的收尾转述是任务流唯一的展示来源。
// 结算写的兜底不能被旧摘要遮住；Router 已经转述时，结算也不能覆盖它。

// Router 的 purpose=summary 发言接管占位行：清掉结算/旧路径留下的摘要，
// 终态展示回落到 Router 的正文。
func TestRouteSummarySayClearsStaleSummary(t *testing.T) {
	ctx := context.Background()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	user := f.addUserActivity(t, "uact-summary")
	task, err := f.store.GetTask(ctx, "task-1")
	must(t, err, "GetTask")
	activities := NewActivityStore(f.store.db)
	act := &TaskActivity{
		ID: "act-stale-summary", TaskID: "task-1", RootID: f.root.ID,
		Type: ActivityTypeAgentReply, Role: RoleAgent, Status: ActivityStatusCompleted,
		Summary: relayPendingNotice, ReplyToID: user, Purpose: "result",
	}
	must(t, activities.Insert(ctx, act), "insert placeholder reply")
	userAct, err := activities.Get(ctx, user)
	must(t, err, "load user activity")

	decision := &RouterDecision{
		ID: "rdec-summary", TaskID: "task-1", RootID: f.root.ID, UserActivityID: user,
		TriggerKind: RouterTriggerRunSettled, TurnID: "revt-turn:summary",
		Status: RouterDecisionApplying,
	}
	action := RouterAction{Seq: 1, Kind: RouterActionSay, Purpose: "summary", Body: "这一轮只改了样式，门禁全绿。"}
	state := &routeApplyState{settleSummarySeq: -1, placeholder: act}
	if err := f.activity.applyRouteSay(ctx, decision, task, userAct, state, action); err != nil {
		t.Fatalf("applyRouteSay: %v", err)
	}

	stored, err := activities.Get(ctx, act.ID)
	must(t, err, "Get activity")
	if stored.Body != action.Body {
		t.Fatalf("body = %q, want Router relay", stored.Body)
	}
	if stored.Summary != "" {
		t.Fatalf("summary = %q, want cleared so the Router body is displayed", stored.Summary)
	}
	loaded, err := f.store.GetTask(ctx, "task-1")
	must(t, err, "GetTask after")
	if loaded.ResultSummary != action.Body {
		t.Fatalf("task result summary = %q, want Router relay", loaded.ResultSummary)
	}
}

// 结算遇到 Router 已经写过的转述行：只推进状态，不写兜底、不恢复节点原文。
func TestSettleWorkflowReplyKeepsRouterAuthoredRelay(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	raw := "节点原文：三处改动都已完成。"
	run, act := seedSettledRun(t, f, raw)
	activities := NewActivityStore(f.tasks.db)
	if err := activities.UpdateBody(ctx, act.ID, "Router 的收尾转述正文"); err != nil {
		t.Fatalf("UpdateBody: %v", err)
	}
	if err := activities.SetRouteFields(ctx, act.ID, "rdec-relay", "", "summary", 1); err != nil {
		t.Fatalf("SetRouteFields: %v", err)
	}

	svc := settleWithCompressor(t, f, &stubCompressor{out: "不该出现的压缩结果"})
	svc.settleWorkflowReply(ctx, f.tasks, run)
	waitTurns(t, svc)

	stored, err := activities.Get(ctx, act.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if stored.Body != "Router 的收尾转述正文" {
		t.Fatalf("body = %q, want Router relay kept", stored.Body)
	}
	if stored.Summary != "" {
		t.Fatalf("summary = %q, want empty (Router relay owns the row)", stored.Summary)
	}
	if strings.Contains(stored.Body+stored.Summary, "节点原文") {
		t.Fatalf("node raw text leaked back into the task stream: %q %q", stored.Body, stored.Summary)
	}
}

// settleWorkflowReply 的正常完成路径（没有 Router 转述）写结构化兜底，
// 节点原文不会出现在活动行或任务行上。
func TestSettleWorkflowReplyStoresNoticeNotNodeOutput(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	raw := "节点原文：三处改动都已完成，测试通过。"
	run, act := seedSettledRun(t, f, raw)

	svc := NewService(testRoots{root: f.root}) // 不装压缩器：兜底必须独立成立
	svc.settleWorkflowReply(ctx, f.tasks, run)

	stored, err := f.service.activities.Get(ctx, act.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if strings.Contains(stored.Summary, "节点原文") || strings.Contains(stored.Body, "节点原文") {
		t.Fatalf("settled reply leaked node output: body=%q summary=%q", stored.Body, stored.Summary)
	}
	if !strings.Contains(stored.Summary, "转述摘要尚未生成") {
		t.Fatalf("summary = %q, want the structured relay notice", stored.Summary)
	}
	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if strings.Contains(task.ResultSummary, "节点原文") {
		t.Fatalf("task result summary leaked node output: %q", task.ResultSummary)
	}
}
