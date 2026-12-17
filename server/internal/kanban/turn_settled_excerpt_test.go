package kanban

import (
	"context"
	"strings"
	"testing"
)

// 超出结算上限时只在末尾截断（不再挖掉中段、插「中间省略 N 字」），
// 并明确置 excerpt_truncated，Router 可据此用 router_read_node_session 读全文。
func TestTurnSettledExcerptTruncatesAtEndWhenOverLimit(t *testing.T) {
	ctx := context.Background()
	f := newTurnSettledFixture(t, "task-excerpt-head-tail", "sess-head-tail")
	excerpt := "【开头】结论写在这里" + strings.Repeat("过程记录。", routerSettlementExcerptRunes) + "【结尾】"
	in := TurnSettledInput{SessionKey: "sess-head-tail", TurnID: "turn-head-tail", Excerpt: excerpt}
	if _, err := f.svc.SettleSessionTurn(ctx, f.rootID, in); err != nil {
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
		t.Fatalf("brief 不应再有中间省略标记：\n%s", brief.Event.Excerpt)
	}
	if !strings.HasPrefix(brief.Event.Excerpt, "【开头】结论写在这里") {
		t.Fatalf("头部结论被截掉：%q", brief.Event.Excerpt[:min(len(brief.Event.Excerpt), 40)])
	}
	if !strings.HasSuffix(brief.Event.Excerpt, "…") {
		t.Fatalf("超限截断应留尾部标记，尾段：%q", brief.Event.Excerpt[max(0, len(brief.Event.Excerpt)-20):])
	}
	if n := len([]rune(brief.Event.Excerpt)); n > routerSettlementExcerptRunes {
		t.Fatalf("excerpt keeps %d runes, want <= %d", n, routerSettlementExcerptRunes)
	}
	if !brief.Event.ExcerptTruncated {
		t.Fatal("excerpt_truncated 应为 true")
	}
}
