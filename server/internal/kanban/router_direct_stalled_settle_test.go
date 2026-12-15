package kanban

import (
	"context"
	"strings"
	"testing"
)

// G-ZM P1.2：direct_stalled 监管回合里 Router 不选 retry_direct 时，
// 被 stall 的那条直连回复行必须结算（标失败并写明原因），不能留 pending/
// running 僵尸行。retry_direct 路径已有 SettleOrphanReply 结算，不重复。

func TestDirectStalledSilentSettlesStalledReply(t *testing.T) {
	f, _ := directStalledFixture(t, RouterSupervisionOn)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_silent", args: map[string]any{}},
	}
	ev := f.insertDirectStalledEvent(t, "direct-silent-turn")
	f.consumeEvents(t)
	f.waitEvent(t, ev.ID, RouterEventDone)

	old := f.activityByID(t, "act-stalled")
	if old.Status == ActivityStatusPending || old.Status == ActivityStatusRunning {
		t.Fatalf("stalled reply left as zombie %q after silent decision", old.Status)
	}
	if old.Status != ActivityStatusFailed && old.Status != ActivityStatusCancelled {
		t.Fatalf("stalled reply status = %q, want a terminal failed/cancelled", old.Status)
	}
	if strings.TrimSpace(old.Summary) == "" {
		t.Fatal("stalled reply settled without a readable summary")
	}
}

func TestDirectStalledEscalateSettlesStalledReply(t *testing.T) {
	f, _ := directStalledFixture(t, RouterSupervisionOn)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_escalate", args: map[string]any{"summary": "直连卡住了，需要你决定"}},
	}
	ev := f.insertDirectStalledEvent(t, "direct-escalate-turn")
	f.consumeEvents(t)
	f.waitEvent(t, ev.ID, RouterEventDone)

	old := f.activityByID(t, "act-stalled")
	if old.Status == ActivityStatusPending || old.Status == ActivityStatusRunning {
		t.Fatalf("stalled reply left as zombie %q after escalate decision", old.Status)
	}
	if old.Status != ActivityStatusFailed && old.Status != ActivityStatusCancelled {
		t.Fatalf("stalled reply status = %q, want a terminal failed/cancelled", old.Status)
	}
}

func TestDirectStalledRetryStillSettlesViaRetryPath(t *testing.T) {
	// 反证：retry_direct 仍走原结算路径并重开，不被新逻辑双重结算。
	f, _ := directStalledFixture(t, RouterSupervisionOn)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_retry_direct", args: map[string]any{"reason": "会话已空闲"}},
	}
	ev := f.insertDirectStalledEvent(t, "direct-retry-settle-turn")
	f.consumeEvents(t)
	f.waitEvent(t, ev.ID, RouterEventDone)

	old := f.activityByID(t, "act-stalled")
	if old.Status != ActivityStatusCancelled {
		t.Fatalf("retry path stalled reply status = %q, want cancelled", old.Status)
	}
	if !strings.Contains(old.Summary, "自动重开") {
		t.Fatalf("retry settle summary = %q, want the retry-path explanation", old.Summary)
	}
	decision, err := NewRouterStore(f.store.db).DecisionByTurn(context.Background(), "task-1", "direct-retry-settle-turn")
	must(t, err, "DecisionByTurn")
	waitForCondition(t, func() bool {
		act, loadErr := NewActivityStore(f.store.db).Get(context.Background(), "direct-retry:"+decision.ID)
		return loadErr == nil && act.Status == ActivityStatusCompleted
	})
}
