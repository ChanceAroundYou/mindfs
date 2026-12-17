package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// turnSettledEventPayload 造一份 turn_settled 载荷；toolCalls 是这一轮会话里
// 真实发生的工具调用次数（0 = 纯文本闲聊）。
func turnSettledEventPayload(t *testing.T, turnID string, toolCalls int) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"session_key": "sess-" + turnID,
		"turn_id":     turnID,
		"has_output":  true,
		"tool_calls":  toolCalls,
		"excerpt":     "#68 本轮跑完三步。待你拍板：1) 是否上线 2) 换哪个模型 3) 要不要改摘要口径",
	})
	must(t, err, "marshal turn_settled payload")
	return string(raw)
}

// consumeTurnSettled 让 Router 消费一条 turn_settled 事件并等它落到终态。
func consumeTurnSettled(t *testing.T, f *coordinateFixture, turnID string, toolCalls int, sayBody string) RouterEvent {
	t.Helper()
	f.agent.calls = []scriptedRouterCall{{tool: "router_message_user", args: map[string]any{
		"body": sayBody, "purpose": "progress",
	}}}
	ev := f.addEvent(t, RouterEvent{
		Kind:           RouterEventTurnSettled,
		TurnID:         turnID,
		UserActivityID: f.addUserActivity(t, "uact-"+turnID),
		PayloadJSON:    turnSettledEventPayload(t, turnID, toolCalls),
	})
	f.router.ConsumeRouterEvents(context.Background(), time.Now().UTC())
	f.waitEvent(t, ev.ID, RouterEventDone)
	return ev
}

// turn_settled 是检查点，不代表任务已收口。progress 不应夺取任务摘要所有权。
func TestTurnSettledProgressOnlyDoesNotWriteCard(t *testing.T) {
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)

	body := "本轮结论：三步都跑通了。待你拍板：1) 是否上线 2) 换哪个模型 3) 要不要改摘要口径"
	consumeTurnSettled(t, f, "turn-tools", 3, body)

	task, err := f.store.GetTask(context.Background(), "task-1")
	must(t, err, "GetTask")
	if strings.TrimSpace(task.ResultSummary) != "" {
		t.Fatalf("result_summary = %q, want empty for checkpoint progress", task.ResultSummary)
	}
}

// 纯文本回合（零工具调用）不能顶成卡片结论：没有执行结果可总结，
// 升上去只会让「每轮闲聊」变成任务摘要。
func TestTurnSettledKeepsProgressWhenTurnHadNoToolCalls(t *testing.T) {
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)

	consumeTurnSettled(t, f, "turn-chat", 0, "收到，我把口径记下来了。")

	task, err := f.store.GetTask(context.Background(), "task-1")
	must(t, err, "GetTask")
	if strings.TrimSpace(task.ResultSummary) != "" {
		t.Fatalf("result_summary = %q, want empty (纯文本回合不该写卡片结论)", task.ResultSummary)
	}
}
