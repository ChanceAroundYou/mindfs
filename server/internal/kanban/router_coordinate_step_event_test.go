package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// step_observed / gate_decided 是账本里的**已知事件**：它们供投影、文件步骤
// 参数等消费者读取，但不属于 Router 的调度触发。消费侧要显式识别并终态收口，
// 不能再打成 `unknown router event kind` —— 那会让真正的未知事件淹没在噪声里。
func TestConsumeRouterEventsTreatsStepAndGateDecidedAsKnownNonScheduling(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		ev   RouterEvent
	}{
		{
			name: "step_observed",
			ev: RouterEvent{
				Kind: RouterEventStepObserved, TurnID: "turn-step", RunID: "run-step",
				NodeID: "node-step", StepID: "step-1", StepKind: RouterStepKindTool, StepSeq: 1,
			},
		},
		{
			name: "gate_decided",
			ev: RouterEvent{
				Kind: RouterEventGateDecided, TurnID: "turn-gate", RunID: "run-gate",
				InstanceKey: "node-gate",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCoordinateFixture(t, RouterModeCoordinate)
			f.stopLoop(t)
			event := f.addEvent(t, tc.ev)

			result, err := f.router.ConsumeRouterEvents(ctx, time.Now().UTC())
			if err != nil {
				t.Fatalf("ConsumeRouterEvents: %v", err)
			}
			if result.Skipped != 1 || result.Enqueued != 0 {
				t.Fatalf("result = %+v, want one skip and no enqueue", result)
			}
			stored := f.eventByID(t, "task-1", event.ID)
			if stored.Status != RouterEventSkipped {
				t.Fatalf("status = %q, want skipped", stored.Status)
			}
			if !strings.Contains(stored.LastError, "non-scheduling event") {
				t.Fatalf("summary = %q, want an explicit non-scheduling reason", stored.LastError)
			}
			if strings.Contains(stored.LastError, "unknown router event kind") {
				t.Fatalf("summary = %q, known kinds must not be reported as unknown", stored.LastError)
			}

			// 幂等：同一批事件再消费一次不会重新计数或改状态。
			result, err = f.router.ConsumeRouterEvents(ctx, time.Now().UTC())
			if err != nil {
				t.Fatalf("ConsumeRouterEvents again: %v", err)
			}
			if result.Skipped != 0 || result.Enqueued != 0 {
				t.Fatalf("second consume = %+v, want no work", result)
			}
		})
	}
}

// 真正未知的 kind 仍走 unknown 分支：放宽已知集合不能把校验一起放宽。
func TestConsumeRouterEventsStillRejectsUnknownKind(t *testing.T) {
	ctx := context.Background()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	event, _, err := f.events.InsertEvent(ctx, RouterEvent{
		RootID: f.root.ID, TaskID: "task-1", Kind: RouterEventKind("bogus"),
		TurnID: "turn-bogus", InstanceKey: "turn-bogus", CreatedAt: time.Now().UTC(),
	})
	if err == nil {
		t.Fatalf("InsertEvent accepted an unknown kind: %+v", event)
	}
	if !strings.Contains(err.Error(), "unknown router event kind") {
		t.Fatalf("err = %v, want unknown kind rejection at the ledger entry", err)
	}
}
