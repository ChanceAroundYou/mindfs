package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// G-ZK 批次 5：用户留言触发的 message_agent/run_workflow 同样要走
// (decision_id, seq) durable intent 账本。重放（进程重启/apply 重试）
// 不得凭空再投一遍；未真正启动（无 started 证据）时才允许交付。

func TestUserMessageLaunchUsesDurableIntentLedger(t *testing.T) {
	for _, kind := range []RouterActionKind{RouterActionMessageAgent, RouterActionRunWorkflow} {
		t.Run(string(kind), func(t *testing.T) {
			f := newRouteFixture(t, RouterModeRoute)
			ctx := context.Background()
			decision := &RouterDecision{
				ID:          "decision-gzk-intent-" + string(kind),
				TaskID:      "task-1",
				RootID:      f.rootID,
				TriggerKind: RouterTriggerUserMessage,
				Status:      RouterDecisionApplying,
				CreatedAt:   time.Now().UTC(),
				Actions:     []RouterAction{{Seq: 2, Kind: kind, Body: "继续做 X"}},
			}
			action := decision.Actions[0]
			calls := 0
			launch := func() (*TaskActivity, error) {
				calls++
				return &TaskActivity{
					ID:        "act-launched",
					TaskID:    "task-1",
					Type:      ActivityTypeAgentReply,
					Status:    ActivityStatusRunning,
					CreatedAt: time.Now().UTC(),
				}, nil
			}

			if _, err := f.activity.dispatchRouteLaunchOnce(ctx, decision, action, launch); err != nil {
				t.Fatalf("first dispatch: %v", err)
			}
			if calls != 1 {
				t.Fatalf("first dispatch calls = %d, want 1", calls)
			}
			effect, err := NewRouterStore(f.store.db).RouteLaunchEffect(ctx, decision.ID, action.Seq)
			if err != nil {
				t.Fatalf("RouteLaunchEffect: %v", err)
			}
			if effect == nil || !effect.Started {
				t.Fatalf("intent ledger must record started after dispatch, got %+v", effect)
			}

			if _, err := f.activity.dispatchRouteLaunchOnce(ctx, decision, action, launch); err != nil {
				t.Fatalf("replay dispatch: %v", err)
			}
			if calls != 1 {
				t.Fatalf("replay must not relaunch, calls = %d", calls)
			}
		})
	}
}

func TestUserMessageLaunchEffectActivityIDIsDeterministic(t *testing.T) {
	decision := &RouterDecision{ID: "deci/x", TriggerKind: RouterTriggerUserMessage}
	action := RouterAction{Seq: 3, Kind: RouterActionMessageAgent}
	first := routeLaunchEffectActivityID(decision, action)
	second := routeLaunchEffectActivityID(decision, action)
	if first == "" || first != second {
		t.Fatalf("effect activity id must be deterministic, got %q / %q", first, second)
	}
	if strings.Contains(first, "/") {
		t.Fatalf("effect activity id must be path-safe, got %q", first)
	}
}
