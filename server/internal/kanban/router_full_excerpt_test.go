package kanban

import (
	"context"
	"strings"
	"testing"
)

// 复现：长回合回复曾被 headTailExcerpt 改写成「…（中间省略 N 字）…」，
// Router 看不到中段内容。修复后应在限额内完整保留。
func TestTurnSettledExcerptKeepsLongReplyIntact(t *testing.T) {
	ctx := context.Background()
	f := newTurnSettledFixture(t, "task-full-excerpt", "sess-full-excerpt")
	head := "【开头】结论写在这里"
	mid := "【中段】关键决策与取舍写在这里"
	tail := "【结尾】下一步与验证方式写在这里"
	excerpt := head + strings.Repeat("过程记录。", 150) + mid + strings.Repeat("补充细节。", 150) + tail
	if n := len([]rune(excerpt)); n <= 1200 {
		t.Fatalf("fixture too short: %d runes", n)
	}
	if _, err := f.svc.SettleSessionTurn(ctx, f.rootID, TurnSettledInput{
		SessionKey: "sess-full-excerpt",
		TurnID:     "turn-full-excerpt",
		Excerpt:    excerpt,
	}); err != nil {
		t.Fatalf("SettleSessionTurn: %v", err)
	}
	events := f.events(t, RouterEventTurnSettled)
	if len(events) != 1 {
		t.Fatalf("turn_settled events = %d, want 1", len(events))
	}
	brief := &SituationBrief{}
	if err := attachRouterEventBrief(ctx, f.store, brief, events[0]); err != nil {
		t.Fatalf("attachRouterEventBrief: %v", err)
	}
	if strings.Contains(brief.Event.Excerpt, "中间省略") {
		t.Fatalf("excerpt still has middle omission:\n%s", brief.Event.Excerpt)
	}
	for _, want := range []string{head, mid, tail} {
		if !strings.Contains(brief.Event.Excerpt, want) {
			t.Fatalf("excerpt lost %q:\n%s", want, brief.Event.Excerpt)
		}
	}
}

// 复现：body_excerpt 曾按 500 字节截断，中文约 166 字就被砍掉，
// 且同一段留言在 trigger 里是完整的、在 recent_activities 里却只剩开头。
func TestBriefActivityExcerptKeepsLongChineseBody(t *testing.T) {
	ctx := context.Background()
	body := strings.Repeat("需", 240) + "【尾部需求】手机端也要保持完整"
	store, task, activityID := newBriefStoreWithUserMessage(t, body)
	brief, err := buildSituationBrief(ctx, store, nil, RouterConfig{}, task, RouterTriggerUserMessage, activityID)
	if err != nil {
		t.Fatalf("buildSituationBrief: %v", err)
	}
	if len(brief.RecentActivities) == 0 {
		t.Fatal("recent activities missing")
	}
	got := brief.RecentActivities[len(brief.RecentActivities)-1].BodyExcerpt
	if got != body {
		t.Fatalf("body_excerpt truncated: len=%d runes (%q)", len([]rune(got)), got)
	}
}

// brief 超 24 KiB 时事件摘录仍受硬上限约束，最后一档只从末尾收缩并置截断标记。
func TestCapSituationBriefTrimsEventExcerptAtEnd(t *testing.T) {
	brief := &SituationBrief{
		Event: &RouterBriefEvent{
			Kind:    string(RouterEventTurnSettled),
			Excerpt: strings.Repeat("长", 12000) + "【尾部】",
		},
		Trigger: RouterBriefTrigger{UserMessage: &RouterBriefUserMessage{Body: strings.Repeat("需", 3000)}},
	}
	capSituationBrief(brief)
	if n := briefSize(brief); n > routerBriefMaxBytes {
		t.Fatalf("brief size = %d bytes, want <= %d", n, routerBriefMaxBytes)
	}
	if !brief.Event.ExcerptTruncated {
		t.Fatal("cap 截断事件摘录后应置 ExcerptTruncated")
	}
	if strings.Contains(brief.Event.Excerpt, "中间省略") {
		t.Fatal("cap 不应插入中间省略")
	}
	if brief.Event.Excerpt == "" {
		t.Fatal("event excerpt 被裁空")
	}
}
