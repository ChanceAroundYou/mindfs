package kanban

import (
	"context"
	"testing"
	"time"
)

// 11.4：已经关闭的节点 Session 不再向仍在运行的任务写 step_observed。
func TestRecordRouterStepSkipsClosedNodeSession(t *testing.T) {
	f := newRouterEventFixture(t)
	ctx := context.Background()
	run := f.addRun(t, "task-1", "run-1", "user", map[string]string{
		"agent-1": RunflowNodeSuccess,
		"agent-2": RunflowNodeRunning,
	})
	f.setTaskStatus(t, "task-1", StatusRunning)
	f.addRunflowNode(t, RunflowNode{
		ID: "nr-old-agent-1", RunID: run.ID, NodeID: "agent-1", Attempt: 1,
		Status: RunflowNodeSuccess, SessionKey: "session-closed",
	})
	f.addRunflowNode(t, RunflowNode{
		ID: "nr-live-agent-2", RunID: run.ID, NodeID: "agent-2", Attempt: 1,
		Status: RunflowNodeRunning, SessionKey: "session-live",
	})
	if _, err := f.store.SetRunflowSessionKey(ctx, run.ID, "session-live"); err != nil {
		t.Fatalf("SetRunflowSessionKey: %v", err)
	}
	if err := f.svc.RecordRouterToolStep(ctx, f.root.ID, "session-closed", "turn-old", "call-late", 1, "late tool"); err != nil {
		t.Fatalf("RecordRouterToolStep: %v", err)
	}
	if events := f.list(t, "task-1"); len(events) != 0 {
		t.Fatalf("closed node session wrote events: %#v", events)
	}
}

// 11.4：已结算 Run 的共享 Session 已关闭后，不再写 step_observed。
func TestRecordRouterStepSkipsClosedRunSharedSession(t *testing.T) {
	f := newRouterEventFixture(t)
	ctx := context.Background()
	run := f.addRun(t, "task-1", "run-closed", "user", map[string]string{
		"agent-1": RunflowNodeSuccess,
		"gate-1":  RunflowNodeSkipped,
		"agent-2": RunflowNodeSuccess,
	})
	f.setTaskStatus(t, "task-1", StatusRunning)
	if _, err := f.store.SetRunflowSessionKey(ctx, run.ID, "session-closed-run"); err != nil {
		t.Fatalf("SetRunflowSessionKey: %v", err)
	}
	if err := f.svc.RecordRouterFileStep(ctx, f.root.ID, "session-closed-run", "turn-old", "src/late.go", 1, "late edit"); err != nil {
		t.Fatalf("RecordRouterFileStep: %v", err)
	}
	if events := f.list(t, "task-1"); len(events) != 0 {
		t.Fatalf("closed run session wrote events: %#v", events)
	}
}

// 11.4 / D05：已完成、已取消或已归档任务不再因孤儿回复产生 turn_interrupted 执行事件。
func TestRecordTurnInterruptedSkipsTerminalAndArchivedTasks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *coordinateFixture)
	}{
		{
			name: "success",
			setup: func(t *testing.T, f *coordinateFixture) {
				must(t, f.store.UpdateTaskStatus(context.Background(), "task-1", StatusSuccess, true), "UpdateTaskStatus(success)")
			},
		},
		{
			name: "cancelled",
			setup: func(t *testing.T, f *coordinateFixture) {
				must(t, f.store.UpdateTaskStatus(context.Background(), "task-1", StatusCancelled, true), "UpdateTaskStatus(cancelled)")
			},
		},
		{
			name: "archived",
			setup: func(t *testing.T, f *coordinateFixture) {
				must(t, f.store.UpdateTaskStatus(context.Background(), "task-1", StatusSuccess, true), "UpdateTaskStatus(success)")
				if _, err := f.store.SetTaskArchived(context.Background(), "task-1", true); err != nil {
					t.Fatalf("SetTaskArchived: %v", err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := turnInterruptedFixture(t, RouterSupervisionOn)
			tc.setup(t, f)
			f.svc.settleOrphanDirectReplies(context.Background(), f.store)
			if events := turnInterruptedEvents(t, f); len(events) != 0 {
				t.Fatalf("terminal/archived task wrote %d turn_interrupted events: %#v", len(events), events)
			}
		})
	}
}

// 11.4：无界事件源扫描同样跳过已归档任务。
func TestScanRouterEventSourcesSkipsArchivedTask(t *testing.T) {
	f := newRouterEventFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	f.addRun(t, "task-1", "run-archived", "user", map[string]string{"agent-1": RunflowNodeRunning})
	f.markOwned(t, "task-1", "run-archived", "decision-archived")
	f.setTaskStatus(t, "task-1", StatusSuccess)
	if _, err := f.store.SetTaskArchived(ctx, "task-1", true); err != nil {
		t.Fatalf("SetTaskArchived: %v", err)
	}
	if res := f.scan(t, now); len(res.Produced) != 0 {
		t.Fatalf("archived scan produced = %#v, want none", res.Produced)
	}
	if events := f.list(t, "task-1"); len(events) != 0 {
		t.Fatalf("archived task events = %#v, want none", events)
	}
}
