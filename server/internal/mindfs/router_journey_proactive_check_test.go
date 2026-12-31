package mindfs

// S12 主动推进旅程（计划第 11 章 / S1 主动预约检查）：
// Router 在普通回合同意「稍后检查」并调用 router_schedule_check 预约 → 预约作为持久化
// 事件落库（同回合重复预约幂等）→ 到期后由真实消费链路驱动 Router 下一回合，回合消息带
// 检查上下文并产生可见进展、预约下一次检查 → 无新变化时不再重复唤醒（同一事件不重复
// 投递、未到期的预约不被消费）→ 终态任务完全不唤醒（无模型调用、无决策、无对话噪声）。
//
// 全程走公开链路：CreateUserActivity / ConsumeRouterEvents / journeyRouterAgent 脚本回合，
// 不直接调内部 helper 模拟竞态。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

type proactiveCheckPayload struct {
	Due     int64  `json:"due"`
	Excerpt string `json:"excerpt"`
}

func decodeProactiveCheckPayload(t *testing.T, raw string) proactiveCheckPayload {
	t.Helper()
	var payload proactiveCheckPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("decode scheduled-check payload %q: %v", raw, err)
	}
	return payload
}

// journeyScheduledChecks 返回任务的 scheduled_check 事件（写入序）。
func journeyScheduledChecks(t *testing.T, f *routeFixture) []RouterEvent {
	t.Helper()
	var out []RouterEvent
	for _, ev := range journeyEvents(t, f) {
		if ev.Kind == RouterEventScheduledCheck && ev.TaskID == "task-1" {
			out = append(out, ev)
		}
	}
	return out
}

// journeyActivityBodies 返回任务对话里全部 activity 的 body，供断言可见进展。
func journeyActivityBodies(t *testing.T, f *routeFixture) []string {
	t.Helper()
	acts, err := NewActivityStore(f.store.db).List(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("List activities: %v", err)
	}
	out := make([]string, 0, len(acts))
	for _, act := range acts {
		out = append(out, act.Body)
	}
	return out
}

// journeyRequireDecisionSays 检查第 n 个决策的 say 正文包含 needle。
// task_activities 退役后，回复正文的真值是决策动作（会话转录同文），
// 不再往活动表写第二份历史。
func journeyRequireDecisionSays(t *testing.T, f *routeFixture, n int, needle, label string) {
	t.Helper()
	decision := journeyWaitDecision(t, f, n)
	for _, action := range decision.Actions {
		if action.Kind == RouterActionSay && strings.Contains(action.Body, needle) {
			return
		}
	}
	t.Fatalf("decision #%d has no say containing %q (%s); actions=%+v", n, needle, label, decision.Actions)
}

// journeyWaitScheduledCheckStatus 轮询直到指定预约事件进入目标状态。
func journeyWaitScheduledCheckStatus(t *testing.T, f *routeFixture, eventID, want string) {
	t.Helper()
	journeyWait(t, 5*time.Second, func() bool {
		for _, ev := range journeyScheduledChecks(t, f) {
			if ev.ID == eventID {
				return ev.Status == want
			}
		}
		return false
	}, fmt.Sprintf("scheduled check %s -> %s", eventID, want))
}

// journeyTimeTravelCheckDue 把预约事件的到期时间拨回过去，模拟等待窗口结束。
// 事件语义（payload.due 判据）不变，只移动时钟。
func journeyTimeTravelCheckDue(t *testing.T, f *routeFixture, eventID string, due int64) {
	t.Helper()
	_, err := f.store.db.ExecContext(context.Background(),
		`UPDATE router_events SET payload_json = json_set(payload_json, '$.due', ?) WHERE id = ?`, due, eventID)
	if err != nil {
		t.Fatalf("time-travel event %s: %v", eventID, err)
	}
}

func TestRouterJourneyProactiveScheduledCheck(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t, RouterModeCoordinate)
	firstDue := time.Now().Add(time.Hour).Round(time.Second).Unix()
	secondDue := time.Now().Add(2 * time.Hour).Round(time.Second).Unix()
	agent := &journeyRouterAgent{steps: [][]journeyRouterCall{
		{ // 回合 0：留言 + 预约检查；同回合重复预约必须幂等成一条事件。
			{Tool: "router_message_user", Args: map[string]any{"purpose": "progress", "body": "先安排其他工作，稍后再检查训练结果"}},
			{Tool: "router_schedule_check", Args: map[string]any{
				"at": time.Unix(firstDue, 0).UTC().Format(time.RFC3339), "reason": "检查训练结果"}},
			{Tool: "router_schedule_check", Args: map[string]any{
				"at": time.Unix(firstDue, 0).UTC().Format(time.RFC3339), "reason": "检查训练结果"}},
		},
		{ // 回合 1：检查到期 → 可见进展 + 预约下一次检查。
			{Tool: "router_message_user", Args: map[string]any{"purpose": "progress", "body": "训练仍在进行，暂无新结果，稍后再查"}},
			{Tool: "router_schedule_check", Args: map[string]any{
				"at": time.Unix(secondDue, 0).UTC().Format(time.RFC3339), "reason": "检查训练结果"}},
		},
	}}
	f.svc.SetRouterAgent(agent)
	f.router.Close()

	if _, _, err := f.activity.CreateUserActivity(ctx, "task-1",
		"训练预计要 40 分钟，先做别的事。", CommentWorkflowChoiceEmpty, nil); err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	journeyWaitDecision(t, f, 1)

	// 预约落库：重复调用幂等，恰好一条 pending 事件，带 at/reason。
	checks := journeyScheduledChecks(t, f)
	if len(checks) != 1 {
		t.Fatalf("scheduled checks = %d, want 1 (duplicate appointment must be idempotent)", len(checks))
	}
	if checks[0].Status != RouterEventPending {
		t.Fatalf("appointment status = %s, want pending", checks[0].Status)
	}
	if payload := decodeProactiveCheckPayload(t, checks[0].PayloadJSON); payload.Due != firstDue || payload.Excerpt != "检查训练结果" {
		t.Fatalf("appointment payload = %+v, want due=%d excerpt=检查训练结果", payload, firstDue)
	}
	// 回合 0 的可见进展落在任务对话里。
	journeyRequireDecisionSays(t, f, 1, "先安排其他工作", "turn-0 progress")

	// 到期：拨回时钟，走真实消费链路驱动 Router 下一回合。
	journeyTimeTravelCheckDue(t, f, checks[0].ID, time.Now().Add(-time.Minute).Unix())
	consumed, err := f.router.ConsumeRouterEvents(ctx, time.Time{})
	if err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	if consumed.Enqueued != 1 {
		t.Fatalf("consume enqueued = %d, want 1 (due appointment must drive a Router turn)", consumed.Enqueued)
	}
	journeyWaitDecision(t, f, 2)

	// 到期回合的消息带检查上下文（预约检查 + 检查项），Router 看到并行动。
	_, _, prompts := agent.snap()
	if len(prompts) < 2 || !strings.Contains(prompts[1], "预约检查") || !strings.Contains(prompts[1], "检查训练结果") {
		t.Fatalf("due-turn prompt lacks check context; prompts=%d", len(prompts))
	}
	journeyWaitScheduledCheckStatus(t, f, checks[0].ID, RouterEventDone)

	// 可见进展：回合 1 留下新留言，并预约下一次检查（到期在未来，仍是 pending）。
	journeyRequireDecisionSays(t, f, 2, "训练仍在进行", "turn-1 progress")
	checks = journeyScheduledChecks(t, f)
	if len(checks) != 2 {
		t.Fatalf("scheduled checks = %d, want 2 after re-arm", len(checks))
	}
	next := checks[1]
	if next.ID == checks[0].ID || next.Status != RouterEventPending {
		t.Fatalf("re-armed appointment = %s/%s, want a fresh pending event", next.ID, next.Status)
	}
	if payload := decodeProactiveCheckPayload(t, next.PayloadJSON); payload.Due != secondDue {
		t.Fatalf("re-armed due = %d, want %d", payload.Due, secondDue)
	}
	if turns, _, _ := agent.snap(); turns != 2 {
		t.Fatalf("router model turns = %d, want 2", turns)
	}

	// 无新变化：再消费一次，已到期的事件不重复投递，未到期的预约不被消费，
	// 不产生第三次模型唤醒或新决策。
	again, err := f.router.ConsumeRouterEvents(ctx, time.Time{})
	if err != nil {
		t.Fatalf("re-consume: %v", err)
	}
	if again.Enqueued != 0 || again.Skipped != 0 {
		t.Fatalf("re-consume enqueued=%d skipped=%d, want 0/0 (no duplicate wake without new change)", again.Enqueued, again.Skipped)
	}
	if decisions := journeyDecisions(t, f); len(decisions) != 2 {
		t.Fatalf("decisions = %d, want 2 (no extra wake)", len(decisions))
	}
	if turns, _, _ := agent.snap(); turns != 2 {
		t.Fatalf("router model turns = %d after re-consume, want still 2", turns)
	}
}

// TestRouterJourneyProactiveCheckTerminalTaskNeverWakes 终态任务（success/cancelled）
// 上的到期预约完全不唤醒：事件被跳过，无模型调用、无决策、无对话噪声。
func TestRouterJourneyProactiveCheckTerminalTaskNeverWakes(t *testing.T) {
	ctx := context.Background()
	for _, terminal := range []string{StatusSuccess, StatusCancelled} {
		t.Run(terminal, func(t *testing.T) {
			f := newRouteFixture(t, RouterModeCoordinate)
			due := time.Now().Add(-time.Minute).Round(time.Second).Unix()
			agent := &journeyRouterAgent{steps: [][]journeyRouterCall{
				{{Tool: "router_stay_silent"}},
			}}
			f.svc.SetRouterAgent(agent)
			f.router.Close()
			if err := f.store.UpdateTaskStatus(ctx, "task-1", terminal, true); err != nil {
				t.Fatalf("UpdateTaskStatus(%s): %v", terminal, err)
			}

			ev, inserted, err := NewRouterStore(f.store.db).InsertEvent(ctx, RouterEvent{
				RootID: f.rootID, TaskID: "task-1", Kind: RouterEventScheduledCheck,
				InstanceKey: fmt.Sprintf("check:%d:训练完成", due),
				PayloadJSON: fmt.Sprintf(`{"due":%d,"excerpt":"训练完成"}`, due),
			})
			if err != nil || !inserted {
				t.Fatalf("InsertEvent: inserted=%v err=%v", inserted, err)
			}
			before := journeyActivityBodies(t, f)
			consumed, err := f.router.ConsumeRouterEvents(ctx, time.Time{})
			if err != nil {
				t.Fatalf("ConsumeRouterEvents: %v", err)
			}
			if consumed.Enqueued != 0 || consumed.Skipped != 1 {
				t.Fatalf("consume enqueued=%d skipped=%d, want 0/1", consumed.Enqueued, consumed.Skipped)
			}
			waitRouterLaneIdle(t, f.router, "task-1", true)
			if turns, _, _ := agent.snap(); turns != 0 {
				t.Fatalf("router model turns = %d, want 0 (terminal task must not wake)", turns)
			}
			if decisions := journeyDecisions(t, f); len(decisions) != 0 {
				t.Fatalf("decisions = %d, want 0", len(decisions))
			}
			events := journeyScheduledChecks(t, f)
			if len(events) != 1 || events[0].ID != ev.ID || events[0].Status != RouterEventSkipped {
				t.Fatalf("appointment = %+v, want %s skipped", events, ev.ID)
			}
			if after := journeyActivityBodies(t, f); len(after) != len(before) {
				t.Fatalf("activities changed on skipped wake: %d -> %d", len(before), len(after))
			}
		})
	}
}
