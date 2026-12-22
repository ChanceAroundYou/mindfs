package kanban

import (
	"strconv"
	"testing"
	"time"
)

// G-UJ（原 G-TB）：gate_waiting 的 Step 身份必须由权威 node run + 代数推导，
// 不随扫描时间或 payload 文本变化；重复扫描必须幂等。
func TestRouterEventSourcesGateWaitingStepIdentity(t *testing.T) {
	f := newRouterEventFixture(t)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	f.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"gate-1": RunflowNodePending})
	f.markOwned(t, "task-1", "run-1", "decision-1")
	f.setTaskStatus(t, "task-1", StatusPending)
	f.addRunflowNode(t, RunflowNode{ID: "run-1:gate-1::0:1", RunID: "run-1", NodeID: "gate-1",
		Status: RunflowNodePending, PendingReason: RunflowNodePendingReasonAwaitingApproval})

	res := f.scan(t, now)
	if len(res.Produced) != 1 || res.Produced[0].Kind != RouterEventGateWaiting {
		t.Fatalf("produced = %+v, want one gate_waiting", res.Produced)
	}
	ev := res.Produced[0]
	if want := "run-1:gate-1::0:1:1"; ev.StepID != want {
		t.Fatalf("step id = %q, want %q (node run + generation)", ev.StepID, want)
	}
	if ev.StepKind != RouterStepKindGate {
		t.Fatalf("step kind = %q, want %q", ev.StepKind, RouterStepKindGate)
	}
	if ev.StepSeq != 1 {
		t.Fatalf("step seq = %d, want generation 1", ev.StepSeq)
	}
	if ev.TurnID == "" {
		t.Fatal("gate_waiting must keep its deterministic turn id")
	}

	again := f.scan(t, now.Add(time.Hour))
	if len(again.Produced) != 0 {
		t.Fatalf("second scan produced %d events, want 0", len(again.Produced))
	}
	rows := f.list(t, "task-1")
	if len(rows) != 1 || rows[0].StepID != ev.StepID || rows[0].StepSeq != ev.StepSeq {
		t.Fatalf("stored gate events = %+v, want the same single step", rows)
	}
}

// 同一 gate 的新等待实例来自就地重排（代数推进）；旧 Step 不被覆盖。
func TestRouterEventSourcesGateWaitingStepPerWaitInstance(t *testing.T) {
	f := newRouterEventFixture(t)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	f.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"gate-1": RunflowNodePending})
	f.markOwned(t, "task-1", "run-1", "decision-1")
	f.setTaskStatus(t, "task-1", StatusPending)
	f.addRunflowNode(t, RunflowNode{ID: "run-1:gate-1::0:1", RunID: "run-1",
		NodeID: "gate-1", Status: RunflowNodePending, PendingReason: RunflowNodePendingReasonAwaitingApproval})

	first := f.scan(t, now)
	if len(first.Produced) != 1 {
		t.Fatalf("produced = %d events, want one per gate wait instance", len(first.Produced))
	}
	// 唯一 Node 模型：就地重排推进同一行的代数，再次进入 waiting。
	if _, err := f.store.db.Exec(`UPDATE runflow_nodes SET execution_gen=1 WHERE id=?`, "run-1:gate-1::0:1"); err != nil {
		t.Fatalf("bump generation: %v", err)
	}
	second := f.scan(t, now.Add(time.Minute))
	if len(second.Produced) != 1 {
		t.Fatalf("requeued scan produced = %d events, want the second wait instance", len(second.Produced))
	}
	evs := append(append([]RouterEvent{}, first.Produced...), second.Produced...)
	steps := map[string]RouterStep{}
	for i, ev := range evs {
		if ev.StepKind != RouterStepKindGate {
			t.Fatalf("event %+v: step kind must be gate", ev)
		}
		if want := "run-1:gate-1::0:1:" + strconv.Itoa(i+1); ev.StepID != want || ev.StepSeq != i+1 {
			t.Fatalf("event %+v: step id/seq = %q/%d, want %q/%d", ev, ev.StepID, ev.StepSeq, want, i+1)
		}
		steps[ev.StepID] = RouterStep{StepID: ev.StepID, TurnID: ev.TurnID}
	}
	if len(steps) != 2 {
		t.Fatalf("gate wait instances collapsed into %d steps, want 2", len(steps))
	}
	if again := f.scan(t, now.Add(time.Hour)); len(again.Produced) != 0 {
		t.Fatalf("repeat scan produced %d events, want 0", len(again.Produced))
	}
	projection, err := ProjectRouterRun(f.list(t, "task-1"))
	if err != nil {
		t.Fatalf("ProjectRouterRun: %v", err)
	}
	if len(projection.Steps) != 2 {
		t.Fatalf("projected steps = %+v, want two gate steps", projection.Steps)
	}
	if len(projection.Turns) != 2 || len(projection.Segments) != 1 || projection.Segments[0].ID != "gate-1" {
		t.Fatalf("projection lost turn/segment: %+v", projection)
	}
}

// 没有 Step 字段的旧 gate_waiting 事件仍可入库、可按原样投影。
func TestRouterEventSourcesGateWaitingKeepsLegacyEventsValid(t *testing.T) {
	f := newRouterEventFixture(t)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	f.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"gate-1": RunflowNodePending})
	f.markOwned(t, "task-1", "run-1", "decision-1")
	f.setTaskStatus(t, "task-1", StatusPending)
	f.addRunflowNode(t, RunflowNode{ID: "run-1:gate-1::0:1", RunID: "run-1",
		NodeID: "gate-1", Status: RunflowNodePending, PendingReason: RunflowNodePendingReasonAwaitingApproval})
	f.scan(t, now)

	legacy := baseRouterEvent(RouterEventGateWaiting, "legacy-gate-instance")
	legacy.NodeID, legacy.ExecutionSegment, legacy.TurnID = "gate-1", "gate-1", "legacy-turn"
	mustInsertRouterEvent(t, f.events, legacy)
	rows := f.list(t, "task-1")
	if len(rows) != 2 {
		t.Fatalf("stored events = %d, want new step event plus legacy event", len(rows))
	}
	projection, err := ProjectRouterRun(rows)
	if err != nil {
		t.Fatalf("ProjectRouterRun with legacy event: %v", err)
	}
	if len(projection.Steps) != 1 || projection.Steps[0].Kind != RouterStepKindGate {
		t.Fatalf("steps = %+v, want only the new gate step", projection.Steps)
	}
	if len(projection.Turns) != 2 {
		t.Fatalf("turns = %+v, want legacy and stepped turns", projection.Turns)
	}
}
