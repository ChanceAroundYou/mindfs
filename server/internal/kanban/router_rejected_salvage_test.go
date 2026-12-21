package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// S2：整轮校验失败时保留纯文本。
//
// 现场（只读诊断报告 R4）：5 条 `ask_user must be the only action` 都是没有
// 来源留言的结算/巡检回合，旧路径无处回落，模型写下的结论跟着动作一起消失，
// 用户侧零可见。task_activities 退役后这里钉住两件事：结论不丢（决策动作承载、
// 摘要按正常回复口径写入），且必须有一条确定 ID 的系统说明解释「为什么这一轮
// 只留下结论」。
//
// 拒绝触发器原为运行期白名单（deliver）；白名单已按 2026-12-17 裁决移除，
// 改用仍然成立的校验层拒绝：终态任务上的 complete_task。
func TestCoordinatorRejectedTurnKeepsVisibleSay(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	// 任务已收口：complete_task 在校验层被拒，整轮失败 —— 这正是要保留文本的场景。
	f.setTaskStatus(t, "task-1", StatusSuccess)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_message_user", args: map[string]any{"body": "结论：两个节点都跑完了，只差最后一步合并。"}},
		{tool: "router_complete_task", args: map[string]any{"summary": "做完了"}},
	}
	f.addUserActivity(t, "uact-salvage")
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventRunSettled, TurnID: "salvage-1", UserActivityID: "uact-salvage"})
	if _, err := f.router.ConsumeRouterEvents(ctx, now); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	got := f.waitEvent(t, ev.ID, RouterEventFailed)
	if !strings.Contains(got.LastError, "complete_task is not allowed") {
		t.Fatalf("event error = %q, want the terminal-task rejection", got.LastError)
	}
	decisions := f.decisions(t, "task-1")
	if len(decisions) != 1 || decisions[0].Status != RouterDecisionRejected {
		t.Fatalf("decisions = %+v, want one rejected decision", decisions)
	}
	decision := decisions[0]
	if runs := f.runs(t); len(runs) != 0 {
		t.Fatalf("rejected turn created runs: %d", len(runs))
	}

	// task_activities 退役后：被拒回合的正文不再落第二份历史 —— 决策动作承载
	// 模型写下的结论，task_activities 只留系统说明行。
	if len(decision.Actions) == 0 || decision.Actions[0].Kind != RouterActionSay ||
		decision.Actions[0].Body != "结论：两个节点都跑完了，只差最后一步合并。" {
		t.Fatalf("the rejected turn dropped its text; actions = %+v", decision.Actions)
	}
	assertNoDecisionReplyRows(t, f.store, "task-1", decision.ID)

	// task_events 承载系统说明：确定性事件 ID 去重，正文/严重度在载荷里。
	notice := findRouterNoteEvent(t, f.store, "task-1", "route-rejected:"+decision.ID+":1")
	// S2 的批准口径是「按 summary 应用」：只进流不占摘要所有权的话，卡片会继续
	// 停在节点原文上，被拒回合的结论仍然到不了用户眼前。
	if task := f.task(t, "task-1"); task.ResultSummary != "结论：两个节点都跑完了，只差最后一步合并。" {
		t.Fatalf("task result summary = %q, want the salvaged text", task.ResultSummary)
	}
	if notice == nil {
		t.Fatal("missing route-rejected notice event")
	}
	if notice.Type != TaskEventRouterNote {
		t.Fatalf("notice type = %q, want %q", notice.Type, TaskEventRouterNote)
	}
	if got := routerNoteSeverity(t, *notice); got != ActivitySeverityInfo {
		t.Fatalf("notice severity = %q, want the neutral diagnostic level", got)
	}
	body := routerNoteBody(t, *notice)
	if !strings.Contains(body, "complete_task is not allowed") {
		t.Fatalf("notice body = %q, want the rejection reason", body)
	}
	if !strings.Contains(body, "结论单独保留") {
		t.Fatalf("notice body = %q, want it to point at the kept reply", body)
	}
}

// 没有可保留文本时也要留说明：否则整轮 rejected 在用户侧仍是「什么都没发生」，
// 只是这次说明会明确写「没有可保留的纯文本结论」。
func TestCoordinatorRejectedTurnWithoutTextStillNotices(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	f.setTaskStatus(t, "task-1", StatusSuccess)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_complete_task", args: map[string]any{"summary": "做完了"}},
	}
	f.addUserActivity(t, "uact-empty")
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventRunSettled, TurnID: "salvage-2", UserActivityID: "uact-empty"})
	if _, err := f.router.ConsumeRouterEvents(ctx, now); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventFailed)
	decisions := f.decisions(t, "task-1")
	if len(decisions) != 1 || decisions[0].Status != RouterDecisionRejected {
		t.Fatalf("decisions = %+v, want one rejected decision", decisions)
	}
	notice := findRouterNoteEvent(t, f.store, "task-1", "route-rejected:"+decisions[0].ID+":0")
	if notice == nil {
		t.Fatal("missing route-rejected notice event")
	}
	if got := routerNoteBody(t, *notice); !strings.Contains(got, "没有可保留的纯文本结论") {
		t.Fatalf("notice body = %q", got)
	}
}
