package kanban

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// 行为：无新增证据的连续心跳只触发一次模型回合；有新输出后才再发心跳。
func TestTaskHealthSweepSuppressesUnchangedHeartbeatsUntilNewEvidence(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	f := newTaskHealthFixture(t, "task-heartbeat-quiet", StatusRunning, "sess-hb-q")
	f.insertRunningReply(t, "act-hb-q", "sess-hb-q", now.Add(-31*time.Minute))

	events, err := f.svc.taskHealthSweep(ctx, f.rootID, now)
	if err != nil {
		t.Fatalf("first sweep: %v", err)
	}
	if len(events) != 1 || events[0].Kind != RouterEventTurnHeartbeat {
		t.Fatalf("first sweep events = %#v, want one turn_heartbeat", events)
	}
	for i, at := range []time.Time{now.Add(30 * time.Minute), now.Add(60 * time.Minute), now.Add(90 * time.Minute)} {
		events, err = f.svc.taskHealthSweep(ctx, f.rootID, at)
		if err != nil {
			t.Fatalf("quiet sweep %d: %v", i, err)
		}
		if len(events) != 0 {
			t.Fatalf("quiet sweep %d at %s produced %#v, want none without new evidence", i, at, events)
		}
	}

	f.svc.NoteSessionTurnOutput(ctx, f.rootID, "sess-hb-q", now.Add(91*time.Minute))
	events, err = f.svc.taskHealthSweep(ctx, f.rootID, now.Add(92*time.Minute))
	if err != nil {
		t.Fatalf("changed sweep: %v", err)
	}
	if len(events) != 1 || events[0].Kind != RouterEventTurnHeartbeat {
		t.Fatalf("changed sweep events = %#v, want one heartbeat after new output", events)
	}
	if !strings.Contains(events[0].PayloadJSON, "evidence_fingerprint") {
		t.Fatalf("heartbeat payload = %s, want evidence fingerprint", events[0].PayloadJSON)
	}
}

func newBoundRunningNode(t *testing.T, f *routerEventFixture, run *WorkflowRun, sessionKey string) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.store.SetWorkflowRunSessionKey(ctx, run.ID, sessionKey); err != nil {
		t.Fatalf("SetWorkflowRunSessionKey: %v", err)
	}
	if err := f.store.UpsertWorkflowNodeRun(ctx, NodeRun{
		ID: "node-run-live", RunID: run.ID, NodeID: "agent-1", Attempt: 1,
		Status: NodeRunRunning, SessionKey: sessionKey,
	}); err != nil {
		t.Fatalf("UpsertWorkflowNodeRun: %v", err)
	}
}

// 行为：找不到当前会话绑定的节点 Run 时不再把 ErrWorkflowNodeRunNotFound
// 当错误反复返回；同一 Step 仍按身份去重，取消的上下文静默收口。
func TestRecordRouterStepSilentlySkipsMissingNodeAndCanceledContext(t *testing.T) {
	f := newRouterEventFixture(t)
	ctx := context.Background()
	run := f.addRun(t, "task-1", "run-1", "user", map[string]string{"agent-1": NodeRunRunning})
	if _, err := f.store.SetWorkflowRunSessionKey(ctx, run.ID, "session-1"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := f.svc.RecordRouterToolStep(ctx, f.root.ID, "session-1", "turn-1", "call-missing-node", 1, "run tests"); err != nil {
			t.Fatalf("RecordRouterToolStep #%d: %v", i, err)
		}
	}
	if events := f.list(t, "task-1"); len(events) != 1 || events[0].Kind != RouterEventStepObserved {
		t.Fatalf("events = %#v, want one deduplicated step_observed", events)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.svc.RecordRouterFileStep(canceled, f.root.ID, "session-1", "turn-1", "src/canceled.go", 2, "edit"); err != nil {
		t.Fatalf("canceled RecordRouterFileStep = %v, want nil", err)
	}
	if events := f.list(t, "task-1"); len(events) != 1 {
		t.Fatalf("canceled event wrote rows: %#v", events)
	}
}

// 行为：已完成或已归档任务不再写 step_observed。
func TestRecordRouterStepSkipsTerminalAndArchivedTasks(t *testing.T) {
	for _, tc := range []struct {
		name     string
		archived bool
	}{
		{name: "terminal"},
		{name: "archived", archived: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRouterEventFixture(t)
			ctx := context.Background()
			run := f.addRun(t, "task-1", "run-terminal-step", "user", map[string]string{"agent-1": NodeRunRunning})
			newBoundRunningNode(t, f, run, "session-1")
			f.setTaskStatus(t, "task-1", StatusSuccess)
			if tc.archived {
				if _, err := f.store.SetTaskArchived(ctx, "task-1", true); err != nil {
					t.Fatalf("SetTaskArchived: %v", err)
				}
			}
			if err := f.svc.RecordRouterToolStep(ctx, f.root.ID, "session-1", "turn-1", "call-after-done", 1, "late"); err != nil {
				t.Fatalf("RecordRouterToolStep: %v", err)
			}
			if events := f.list(t, "task-1"); len(events) != 0 {
				t.Fatalf("terminal/archived task wrote step events: %#v", events)
			}
		})
	}
}

// 行为：已归档任务不再进入事件源扫描；调度事件账本不新增任何行。
func TestRouterEventSourceScanSkipsArchivedTask(t *testing.T) {
	f := newRouterEventFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	f.addRun(t, "task-1", "run-archived", "user", map[string]string{"agent-1": NodeRunRunning})
	f.markOwned(t, "task-1", "run-archived", "decision-archived")
	f.setTaskStatus(t, "task-1", StatusSuccess)
	if _, err := f.store.SetTaskArchived(ctx, "task-1", true); err != nil {
		t.Fatalf("SetTaskArchived: %v", err)
	}
	res, err := f.svc.scanRouterEventSourcesBounded(ctx, f.root.ID, now, routerCoordinateScanWindow)
	if err != nil {
		t.Fatalf("scanRouterEventSourcesBounded: %v", err)
	}
	if len(res.Produced) != 0 {
		t.Fatalf("archived scan produced = %#v, want none", res.Produced)
	}
	if events := f.list(t, "task-1"); len(events) != 0 {
		t.Fatalf("archived task events = %#v, want none", events)
	}
}

type blockingTurnAgent struct {
	once    sync.Once
	started chan struct{}
	release chan struct{}
	mu      sync.Mutex
	req     RouterAgentRequest
	closes  int
}

func newBlockingTurnAgent() *blockingTurnAgent {
	return &blockingTurnAgent{started: make(chan struct{}), release: make(chan struct{})}
}

func (a *blockingTurnAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.mu.Lock()
	a.req = req
	a.mu.Unlock()
	a.once.Do(func() { close(a.started) })
	select {
	case <-a.release:
		return RouterAgentResult{SessionKey: "router-event-session", FinalText: ""}, nil
	case <-ctx.Done():
		return RouterAgentResult{}, ctx.Err()
	}
}

func (a *blockingTurnAgent) CloseRouterSession(context.Context, string, string) error {
	a.mu.Lock()
	a.closes++
	a.mu.Unlock()
	return nil
}

// 行为：事件/心跳来源同样持有 turnGate，空闲清扫在回合执行中拿不到 gate，
// 不会提前关闭会话或回收工具；事件回合拿到与普通回合同一套工具环境。
func TestEventTurnSharesTurnGateWithIdleSweep(t *testing.T) {
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	agent := newBlockingTurnAgent()
	f.svc.SetRouterAgent(agent)
	ctx := context.Background()
	routerStore := NewRouterStore(f.store.db)
	if err := routerStore.UpsertSession(ctx, &RouterSessionRecord{
		Scope: RouterScopeTask, OwnerID: "task-1", RootID: f.root.ID,
		SessionKey: "router-session-live", PromptHash: RouterPromptHash(), Status: RouterSessionActive,
		LastTurnAt: time.Now().Add(-2 * time.Hour).UTC(),
	}); err != nil {
		t.Fatalf("UpsertSession: %v", err)
	}
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventTurnHeartbeat, TurnID: "turn-gate-event"})
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.router.runRouterTurn("task-1", RouterTrigger{
			Kind: RouterTriggerTurnHeartbeat, TaskID: "task-1", RootID: f.root.ID,
			TurnID: "turn-gate-event", Event: &ev,
		})
	}()
	select {
	case <-agent.started:
	case <-time.After(5 * time.Second):
		t.Fatal("event turn did not reach model")
	}

	f.router.sweepIdleOnce(time.Hour)
	record, err := routerStore.Session(ctx, RouterScopeTask, "task-1")
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if record == nil || record.Status != RouterSessionActive {
		t.Fatalf("session during event turn = %#v, want active", record)
	}
	agent.mu.Lock()
	closes := agent.closes
	tools := len(agent.req.Tools)
	prompt := agent.req.Prompt
	agent.mu.Unlock()
	if closes != 0 {
		t.Fatalf("idle sweep closed event turn session %d times", closes)
	}
	if tools == 0 || strings.TrimSpace(prompt) == "" {
		t.Fatalf("event turn tools=%d prompt=%q, want unified tool lifecycle", tools, prompt)
	}

	close(agent.release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("event turn did not finish")
	}
	gate := f.router.turnGate("task-1")
	if !gate.TryLock() {
		t.Fatal("event turn did not release turnGate")
	}
	gate.Unlock()
}
