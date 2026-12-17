package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// S3：动作组合被校验拒掉后，先给模型一次有限修复；修好了照常应用，
// 修不好才留下一条中性说明（信息级、诊断层），不再整轮标红。
//
// 拒绝触发器原为运行期白名单（deliver）；白名单已按 2026-12-17 裁决移除，
// 改用仍然成立的校验层拒绝：终态任务上的 complete_task。
func TestRejectedTurnGetsOneBoundedRepair(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	f.setTaskStatus(t, "task-1", StatusSuccess)
	f.agent.steps = [][]scriptedRouterCall{
		{
			{tool: "router_message_user", args: map[string]any{"body": "第一版结论"}},
			{tool: "router_complete_task", args: map[string]any{"summary": "做完了"}},
		},
		{
			{tool: "router_message_user", args: map[string]any{"body": "修正后的结论"}},
		},
	}
	f.addUserActivity(t, "uact-repair")
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventRunSettled, TurnID: "repair-1", UserActivityID: "uact-repair"})
	if _, err := f.router.ConsumeRouterEvents(ctx, now); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventDone)

	if got := len(f.agent.sessions); got != 2 {
		t.Fatalf("router turns = %d, want 2 (original + one repair)", got)
	}
	decisions := f.decisions(t, "task-1")
	if len(decisions) != 1 || decisions[0].Status != RouterDecisionApplied {
		t.Fatalf("decisions = %+v, want one applied decision after repair", decisions)
	}
	activities, err := NewActivityStore(f.store.db).List(ctx, "task-1")
	must(t, err, "List activities")
	for _, act := range activities {
		if strings.HasPrefix(act.ID, "route-rejected:") {
			t.Fatalf("repaired turn still wrote a rejection notice: %+v", act)
		}
	}
}

// 修复回合如果落到了另一个会话，decision 要记住修复所在的会话，
// 否则下一轮会回到旧会话，丢掉修复回合的上下文。
func TestRepairTurnSessionKeyFollowsRepair(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	f.setTaskStatus(t, "task-1", StatusSuccess)
	f.agent.steps = [][]scriptedRouterCall{
		{
			{tool: "router_message_user", args: map[string]any{"body": "第一版结论"}},
			{tool: "router_complete_task", args: map[string]any{"summary": "做完了"}},
		},
		{
			{tool: "router_message_user", args: map[string]any{"body": "修正后的结论"}},
		},
	}
	f.agent.sessionKeys = []string{"router-before-repair", "router-after-repair"}
	f.addUserActivity(t, "uact-session")
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventRunSettled, TurnID: "repair-session", UserActivityID: "uact-session"})
	if _, err := f.router.ConsumeRouterEvents(ctx, now); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventDone)

	decisions := f.decisions(t, "task-1")
	if len(decisions) != 1 || decisions[0].Status != RouterDecisionApplied {
		t.Fatalf("decisions = %+v, want one applied decision after repair", decisions)
	}
	if decisions[0].RouterSessionKey != "router-after-repair" {
		t.Fatalf("router_session_key = %q, want router-after-repair", decisions[0].RouterSessionKey)
	}
}

// 修复也失败时：仍然只留一条中性说明，不把整轮标成 error。
func TestUnrepairableTurnLeavesOneNeutralNotice(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	f.setTaskStatus(t, "task-1", StatusSuccess)
	bad := []scriptedRouterCall{
		{tool: "router_message_user", args: map[string]any{"body": "第一版结论"}},
		{tool: "router_complete_task", args: map[string]any{"summary": "做完了"}},
	}
	f.agent.steps = [][]scriptedRouterCall{bad, bad}
	f.addUserActivity(t, "uact-unrepairable")
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventRunSettled, TurnID: "repair-2", UserActivityID: "uact-unrepairable"})
	if _, err := f.router.ConsumeRouterEvents(ctx, now); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventFailed)
	if got := len(f.agent.sessions); got != 2 {
		t.Fatalf("router turns = %d, want exactly one repair attempt", got)
	}
	decisions := f.decisions(t, "task-1")
	if len(decisions) != 1 || decisions[0].Status != RouterDecisionRejected {
		t.Fatalf("decisions = %+v, want one rejected decision", decisions)
	}
	activities, err := NewActivityStore(f.store.db).List(ctx, "task-1")
	must(t, err, "List activities")
	var notice *TaskActivity
	for _, act := range activities {
		if act.ID == "route-rejected:"+decisions[0].ID+":1" {
			notice = act
		}
	}
	if notice == nil {
		t.Fatalf("missing neutral notice; activities = %+v", activities)
	}
	if notice.Severity != ActivitySeverityInfo {
		t.Fatalf("notice severity = %q, want info (neutral)", notice.Severity)
	}
	if notice.Class != ActivityClassDiagnostic {
		t.Fatalf("notice class = %q, want diagnostic", notice.Class)
	}
}
