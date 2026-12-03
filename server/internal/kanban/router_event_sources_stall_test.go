package kanban

import (
	"strings"
	"testing"
	"time"
)

// stallFixture 造一条 running 的 Router-owned Run，节点启动时间可控。
func newStallFixture(t *testing.T, startedAt time.Time, sessionKey string) *routerEventFixture {
	t.Helper()
	f := newRouterEventFixture(t)
	f.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"agent-1": NodeRunRunning})
	f.markOwned(t, "task-1", "run-1", "decision-1")
	f.setTaskStatus(t, "task-1", StatusRunning)
	f.addNodeRun(t, NodeRun{ID: "run-1:agent-1::0:1", RunID: "run-1", NodeID: "agent-1",
		Attempt: 1, Status: NodeRunRunning, SessionKey: sessionKey, StartedAt: startedAt})
	return f
}

// 行为 6：stall 只认明确证据——无 probe / active / 单次 inactive / 时长不足都不产。
func TestRouterEventSourcesStallRequiresExplicitEvidence(t *testing.T) {
	base := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	inactive := func(string) bool { return false }
	active := func(string) bool { return true }
	t.Run("no probe", func(t *testing.T) {
		f := newStallFixture(t, base.Add(-2*time.Minute), "sess-1")
		f.scan(t, base)
		if res := f.scan(t, base.Add(time.Minute)); len(res.Produced) != 0 {
			t.Fatalf("no probe produced %+v", res.Produced)
		}
	})
	t.Run("single inactive", func(t *testing.T) {
		f := newStallFixture(t, base.Add(-2*time.Minute), "sess-1")
		f.svc.SetSessionRunningProbe(inactive)
		if res := f.scan(t, base); len(res.Produced) != 0 {
			t.Fatalf("first inactive produced %+v", res.Produced)
		}
	})
	t.Run("gap under 30s", func(t *testing.T) {
		f := newStallFixture(t, base.Add(-2*time.Minute), "sess-1")
		f.svc.SetSessionRunningProbe(inactive)
		f.scan(t, base)
		if res := f.scan(t, base.Add(20*time.Second)); len(res.Produced) != 0 {
			t.Fatalf("sub-30s confirmation produced %+v", res.Produced)
		}
	})
	t.Run("active breaks the pair", func(t *testing.T) {
		f := newStallFixture(t, base.Add(-2*time.Minute), "sess-1")
		f.svc.SetSessionRunningProbe(inactive)
		f.scan(t, base)
		f.svc.SetSessionRunningProbe(active)
		f.scan(t, base.Add(31*time.Second))
		f.svc.SetSessionRunningProbe(inactive)
		if res := f.scan(t, base.Add(62*time.Second)); len(res.Produced) != 0 {
			t.Fatalf("inactive after active produced %+v", res.Produced)
		}
	})
	t.Run("runtime under 60s", func(t *testing.T) {
		f := newStallFixture(t, base.Add(-5*time.Second), "sess-1")
		f.svc.SetSessionRunningProbe(inactive)
		f.scan(t, base)
		if res := f.scan(t, base.Add(31*time.Second)); len(res.Produced) != 0 {
			t.Fatalf("young running node produced %+v", res.Produced)
		}
	})
	t.Run("no session key", func(t *testing.T) {
		f := newStallFixture(t, base.Add(-2*time.Minute), "")
		f.svc.SetSessionRunningProbe(inactive)
		f.scan(t, base)
		if res := f.scan(t, base.Add(31*time.Second)); len(res.Produced) != 0 {
			t.Fatalf("unbound session produced %+v", res.Produced)
		}
	})
	t.Run("confirmed inactive", func(t *testing.T) {
		f := newStallFixture(t, base.Add(-2*time.Minute), "sess-1")
		f.svc.SetSessionRunningProbe(inactive)
		f.scan(t, base)
		res := f.scan(t, base.Add(31*time.Second))
		if len(res.Produced) != 1 || res.Produced[0].Kind != RouterEventRunStalled {
			t.Fatalf("confirmed inactive produced %+v, want one run_stalled", res.Produced)
		}
	})
}

// 行为 7：同一 Run 同一 5 分钟桶只一条；跨桶才允许第二条。
func TestRouterEventSourcesStallDedupesPerBucket(t *testing.T) {
	base := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	f := newStallFixture(t, base.Add(-2*time.Minute), "sess-1")
	f.svc.SetSessionRunningProbe(func(string) bool { return false })

	f.scan(t, base)
	if res := f.scan(t, base.Add(31*time.Second)); len(res.Produced) != 1 {
		t.Fatalf("first bucket produced %d, want 1", len(res.Produced))
	}
	for _, offset := range []time.Duration{61 * time.Second, 91 * time.Second, 2 * time.Minute} {
		if res := f.scan(t, base.Add(offset)); len(res.Produced) != 0 {
			t.Fatalf("same bucket offset %v produced %d, want 0", offset, len(res.Produced))
		}
	}
	res := f.scan(t, base.Add(6*time.Minute))
	if len(res.Produced) != 1 || res.Produced[0].Kind != RouterEventRunStalled {
		t.Fatalf("next bucket produced %+v, want one run_stalled", res.Produced)
	}
	if rows := f.list(t, "task-1"); countKind(rows, RouterEventRunStalled) != 2 {
		t.Fatalf("stall rows = %d, want 2 distinct buckets", countKind(rows, RouterEventRunStalled))
	}
}

// 行为 11：真实 stall 事件必须带 Workflow 节点执行档，并可直接投影成 segment/turn。
func TestRouterEventSourcesStallEnvelopeProjectsRunTrajectory(t *testing.T) {
	f := newRouterEventFixture(t)
	base := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	f.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"agent-1": NodeRunRunning})
	f.markOwned(t, "task-1", "run-1", "decision-1")
	f.setTaskStatus(t, "task-1", StatusRunning)
	f.addNodeRun(t, NodeRun{ID: "run-1:agent-1::0:1", RunID: "run-1", NodeID: "agent-1",
		Attempt: 1, Status: NodeRunRunning, SessionKey: "sess-agent", Agent: "implementer",
		Harness: "claude", Model: "sonnet", StartedAt: base.Add(-2 * time.Minute)})
	f.svc.SetSessionRunningProbe(func(string) bool { return false })
	f.scan(t, base)
	res := f.scan(t, base.Add(31*time.Second))
	if len(res.Produced) != 1 || res.Produced[0].Kind != RouterEventRunStalled {
		t.Fatalf("produced = %+v, want one run_stalled", res.Produced)
	}

	events := f.list(t, "task-1")
	if len(events) != 1 {
		t.Fatalf("stored events = %d, want 1", len(events))
	}
	ev := events[0]
	if ev.EventSchema != "router.event/v1" || ev.Category != "lifecycle" || ev.Subtype != string(RouterEventRunStalled) {
		t.Fatalf("event envelope = %q/%q/%q", ev.EventSchema, ev.Category, ev.Subtype)
	}
	if ev.NodeID != "agent-1" || ev.ExecutionSegment != "agent-1" || ev.Agent != "implementer" || ev.Harness != "claude" || ev.Model != "sonnet" {
		t.Fatalf("node envelope = %#v", ev)
	}
	if !strings.Contains(ev.Summary, "run_stalled") || !strings.Contains(ev.Summary, "agent-1") {
		t.Fatalf("summary = %q, want kind and node", ev.Summary)
	}
	if ev.ArtifactRef != "session:sess-agent" {
		t.Fatalf("artifact_ref = %q, want session ref", ev.ArtifactRef)
	}

	projection, err := ProjectRouterRun(events)
	if err != nil {
		t.Fatalf("ProjectRouterRun: %v", err)
	}
	if len(projection.Segments) != 1 || len(projection.Turns) != 1 {
		t.Fatalf("projection = %#v, want one segment and turn", projection)
	}
	segment, turn := projection.Segments[0], projection.Turns[0]
	if segment.ID != "agent-1" || segment.NodeID != "agent-1" || segment.Agent != "implementer" || segment.Harness != "claude" || segment.Model != "sonnet" {
		t.Fatalf("segment = %#v, want node metadata", segment)
	}
	if turn.ExecutionSegment != "agent-1" || turn.Harness != "claude" || turn.Model != "sonnet" {
		t.Fatalf("turn = %#v, want node execution metadata", turn)
	}
	if len(segment.TurnIDs) != 1 || segment.TurnIDs[0] != turn.ID {
		t.Fatalf("segment turn ids = %v, want %q", segment.TurnIDs, turn.ID)
	}
}

func TestRouterEventSourcesRunFailedCarriesFailureNodeEnvelope(t *testing.T) {
	f := newRouterEventFixture(t)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	f.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"agent-1": NodeRunFail})
	f.markOwned(t, "task-1", "run-1", "decision-1")
	f.setTaskStatus(t, "task-1", StatusFail)
	f.addNodeRun(t, NodeRun{ID: "run-1:agent-1::0:1", RunID: "run-1", NodeID: "agent-1",
		Attempt: 1, Status: NodeRunFail, Agent: "implementer", Harness: "claude", Model: "sonnet"})
	f.addNodeRun(t, NodeRun{ID: "run-1:agent-1::0:2", RunID: "run-1", NodeID: "agent-1",
		Attempt: 2, PrevAttemptID: "run-1:agent-1::0:1", Status: NodeRunFail, SessionKey: "sess-retry",
		Agent: "implementer", Harness: "codex", Model: "opus"})

	res := f.scan(t, now)
	if len(res.Produced) != 1 || res.Produced[0].Kind != RouterEventRunFailed {
		t.Fatalf("produced = %+v, want one run_failed", res.Produced)
	}
	events := f.list(t, "task-1")
	if len(events) != 1 {
		t.Fatalf("stored events = %d, want 1", len(events))
	}
	ev := events[0]
	if ev.Subtype != string(RouterEventRunFailed) || ev.NodeID != "agent-1" || ev.ExecutionSegment != "agent-1" {
		t.Fatalf("failure envelope = %#v", ev)
	}
	if ev.Harness != "codex" || ev.Model != "opus" || ev.ArtifactRef != "session:sess-retry" {
		t.Fatalf("latest attempt metadata = %#v, want attempt 2", ev)
	}

	projection, err := ProjectRouterRun(events)
	if err != nil {
		t.Fatalf("ProjectRouterRun: %v", err)
	}
	if len(projection.Segments) != 1 || len(projection.Turns) != 1 || projection.Segments[0].Model != "opus" || projection.Turns[0].Model != "opus" {
		t.Fatalf("projection = %#v, want attempt 2 model on segment and turn", projection)
	}
}
