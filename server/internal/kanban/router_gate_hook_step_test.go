package kanban

import (
	"context"
	"testing"
	"time"
)

// G-UJ（原 G-TB）：Hook 与扫描必须从同一权威 node run/attempt 得到同一 Step 身份，
// 否则同一等待事实会因 unique_key 不同而落两条账本行。
func TestRouterGateWaitingHookThenScanOneStep(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-gate-hook-step", "run-gate-hook-step", humanGateGraph())
	acts := NewActivityStore(store.db)
	if err := acts.Insert(ctx, &TaskActivity{ID: "uact-gate-hook-step", TaskID: run.TaskID, RootID: root.ID,
		Type: ActivityTypeUserMessage, Author: "user", Role: "user", Body: "请执行"}); err != nil {
		t.Fatalf("insert user activity: %v", err)
	}
	if err := acts.Insert(ctx, &TaskActivity{ID: "reply-gate-hook-step", TaskID: run.TaskID, RootID: root.ID,
		Type: ActivityTypeAgentReply, RunID: run.ID, RouterDecisionID: "decision-gate-hook-step",
		ReplyToID: "uact-gate-hook-step", Status: ActivityStatusRunning}); err != nil {
		t.Fatalf("insert reply activity: %v", err)
	}
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}
	runflowNodes, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListRunflowNodes: %v", err)
	}
	var gate RunflowNode
	for _, nr := range runflowNodes {
		if nr.NodeID == "gate" && nr.Status == RunflowNodeWaitingUser {
			gate = nr
		}
	}
	if gate.ID == "" {
		t.Fatalf("gate node runs = %+v, want one waiting gate", runflowNodes)
	}

	res, err := svc.ScanRouterEventSources(ctx, root.ID, time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("ScanRouterEventSources: %v", err)
	}
	for _, ev := range res.Produced {
		if ev.Kind == RouterEventGateWaiting {
			t.Fatalf("scan produced a second gate_waiting after the hook: %+v", ev)
		}
	}

	events, err := NewRouterStore(store.db).ListEventsByTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListEventsByTask: %v", err)
	}
	var gates []RouterEvent
	for _, ev := range events {
		if ev.Kind == RouterEventGateWaiting {
			gates = append(gates, ev)
		}
	}
	if len(gates) != 1 {
		t.Fatalf("gate_waiting rows = %d, want 1", len(gates))
	}
	ev := gates[0]
	wantStepID := gate.ID + ":1"
	if ev.StepID != wantStepID || ev.StepKind != RouterStepKindGate || ev.StepSeq != int(gate.ExecutionGen)+1 {
		t.Fatalf("gate step = %q/%q/%d, want %q/%q/%d", ev.StepID, ev.StepKind, ev.StepSeq,
			wantStepID, RouterStepKindGate, int(gate.ExecutionGen)+1)
	}
	projection, err := ProjectRouterRun(events)
	if err != nil {
		t.Fatalf("ProjectRouterRun: %v", err)
	}
	if len(projection.Steps) != 1 || projection.Steps[0].StepID != wantStepID {
		t.Fatalf("projected steps = %+v, want one gate step %q", projection.Steps, wantStepID)
	}
}
