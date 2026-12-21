package kanban

import (
	"context"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// W3-2：任务级巡检。
//
// 既有的监管只会在**事件**上被唤醒：Run 失败、gate 等待、会话探针空闲停摆。
// 三种现场它都看不见 —— 回合在跑但一个字节都不吐（挂死）、任务写着 running 而
// 底下什么都没了（重启/崩溃留下的孤儿）、waiting_user 却有会话在跑。这三种
// 恰恰是「重启后不会主动恢复」的现场，所以要有一拍一次的巡检。

func TestClassifyTaskHealth(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	runningReply := taskHealthReply{ActivityID: "act-1", SessionKey: "s-1", CreatedAt: now.Add(-30 * time.Minute)}
	freshReply := runningReply
	freshReply.LastOutput, freshReply.OutputKnown = now.Add(-time.Minute), true
	staleReply := runningReply
	staleReply.LastOutput, staleReply.OutputKnown = now.Add(-11*time.Minute), true
	unknownReply := runningReply // 水位未知：刚重启，不能判停滞

	cases := []struct {
		name string
		in   taskHealthInput
		want taskHealth
	}{
		{
			name: "running with stale watermark is a stalled turn even while the probe says replying",
			in: taskHealthInput{Status: StatusRunning, Now: now,
				Replies: []taskHealthReply{staleReply}, SessionLive: true, OpenNodes: true},
			want: taskHealthStalledTurn,
		},
		{
			name: "running with fresh output is healthy",
			in: taskHealthInput{Status: StatusRunning, Now: now,
				Replies: []taskHealthReply{freshReply}, SessionLive: true},
			want: taskHealthHealthy,
		},
		{
			name: "running without a watermark is unknown, never stalled",
			in: taskHealthInput{Status: StatusRunning, Now: now,
				Replies: []taskHealthReply{unknownReply}, SessionLive: true},
			want: taskHealthHealthy,
		},
		{
			name: "running with nothing alive underneath is orphaned",
			in:   taskHealthInput{Status: StatusRunning, Now: now},
			want: taskHealthOrphaned,
		},
		{
			name: "running with open nodes is not orphaned",
			in:   taskHealthInput{Status: StatusRunning, Now: now, OpenNodes: true},
			want: taskHealthHealthy,
		},
		{
			name: "running with a live session but no reply row is healthy",
			in:   taskHealthInput{Status: StatusRunning, Now: now, SessionLive: true},
			want: taskHealthHealthy,
		},
		{
			name: "waiting_user with a replying session is waiting_busy",
			in: taskHealthInput{Status: StatusPending, Now: now,
				Replies: []taskHealthReply{freshReply}, SessionLive: true},
			want: taskHealthWaitingBusy,
		},
		{
			name: "waiting_user and idle is healthy",
			in:   taskHealthInput{Status: StatusPending, Now: now},
			want: taskHealthHealthy,
		},
		{
			name: "paused is healthy",
			in:   taskHealthInput{Status: StatusPending, Now: now, Replies: []taskHealthReply{staleReply}},
			want: taskHealthHealthy,
		},
		{
			name: "terminal is healthy",
			in:   taskHealthInput{Status: StatusSuccess, Now: now},
			want: taskHealthHealthy,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyTaskHealth(tc.in); got != tc.want {
				t.Fatalf("classifyTaskHealth = %q, want %q", got, tc.want)
			}
		})
	}
}

type taskHealthFixture struct {
	svc    *Service
	store  *TaskStore
	root   fs.RootInfo
	rootID string
	taskID string
}

func newTaskHealthFixture(t *testing.T, taskID, status, mainSession string) *taskHealthFixture {
	t.Helper()
	svc, root := newTestService(t, nil)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("task store: %v", err)
	}
	if _, err := store.CreateTask(context.Background(),
		Task{ID: taskID, RootID: root.ID, Name: "巡检", Status: status, MainSessionKey: mainSession},
		TaskEvent{ID: taskID + "-created", TaskID: taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return &taskHealthFixture{svc: svc, store: store, root: root, rootID: root.ID, taskID: taskID}
}

// insertRunningNode 是 G-WTQ 退役后的「在飞回合」现场：running 节点行带会话绑定。
// 旧 fixture 用 task_activities 回复行，新运行时的存活真值是节点行。
func (f *taskHealthFixture) insertRunningNode(t *testing.T, runID, nodeID, sessionKey string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	stamp := at.UTC().Format(time.RFC3339Nano)
	if _, err := f.store.db.ExecContext(ctx, `
INSERT INTO runflows (id, task_id, graph_json, created_at, updated_at)
VALUES (?, ?, '{}', ?, ?)`, runID, f.taskID, stamp, stamp); err != nil {
		t.Fatalf("insert run: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `
INSERT INTO runflow_nodes (id, run_id, node_id, session_key, status, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)`, nodeID, runID, nodeID, sessionKey, RunflowNodeRunning, stamp, stamp); err != nil {
		t.Fatalf("insert node run: %v", err)
	}
}

func (f *taskHealthFixture) insertOpenNode(t *testing.T, runID, runflowNodeID string) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.store.db.ExecContext(ctx, `
INSERT INTO runflows (id, task_id, graph_json, created_at, updated_at)
VALUES (?, ?, '{}', '2026-11-22T11:00:00Z', '2026-11-22T11:00:00Z')`, runID, f.taskID); err != nil {
		t.Fatalf("insert run: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `
INSERT INTO runflow_nodes (id, run_id, node_id, status, created_at, updated_at)
VALUES (?, ?, 'agent1', ?, '2026-11-22T11:00:00Z', '2026-11-22T11:00:00Z')`, runflowNodeID, runID, RunflowNodeRunning); err != nil {
		t.Fatalf("insert node run: %v", err)
	}
}

func (f *taskHealthFixture) events(t *testing.T) []RouterEvent {
	t.Helper()
	events, err := NewRouterStore(f.store.db).ListEventsByTask(context.Background(), f.taskID)
	if err != nil {
		t.Fatalf("ListEventsByTask: %v", err)
	}
	var out []RouterEvent
	for _, ev := range events {
		if ev.Kind == RouterEventTurnStalled || ev.Kind == RouterEventTaskOrphaned || ev.Kind == RouterEventTurnHeartbeat {
			out = append(out, ev)
		}
	}
	return out
}

func TestClassifyTaskHealthHeartbeatAnchor(t *testing.T) {
	start := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	in := taskHealthInput{
		Status: StatusRunning,
		Now:    start.Add(31 * time.Minute),
		Replies: []taskHealthReply{{
			ActivityID: "act-hb", SessionKey: "sess-hb", CreatedAt: start,
		}},
		Heartbeat: &taskHealthHeartbeat{
			ActivityID: "act-hb", SessionKey: "sess-hb", StartedAt: start,
		},
	}
	if got := classifyTaskHealth(in); got != taskHealthHeartbeatDue {
		t.Fatalf("heartbeat = %q, want %q", got, taskHealthHeartbeatDue)
	}
	in.LastReportAt = start.Add(10 * time.Minute)
	if got := classifyTaskHealth(in); got != taskHealthHealthy {
		t.Fatalf("recent report heartbeat = %q, want healthy", got)
	}
	in.LastReportAt = time.Time{}
	in.LastHeartbeatAt = start.Add(30 * time.Minute)
	if got := classifyTaskHealth(in); got != taskHealthHealthy {
		t.Fatalf("recent heartbeat = %q, want healthy", got)
	}
}

func TestTaskHealthSweepEmitsHeartbeatOncePerAnchor(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	f := newTaskHealthFixture(t, "task-heartbeat", StatusRunning, "sess-hb")
	// G-WTQ 退役：在飞回合的证据是 running 节点行，不再是有回复活动行。
	f.insertRunningNode(t, "run-hb", "node-hb", "sess-hb", now.Add(-31*time.Minute))
	f.svc.NoteSessionTurnOutput(ctx, f.rootID, "sess-hb", now.Add(-time.Minute))

	events, err := f.svc.taskHealthSweep(ctx, f.rootID, now)
	if err != nil {
		t.Fatalf("first sweep: %v", err)
	}
	if len(events) != 1 || events[0].Kind != RouterEventTurnHeartbeat {
		t.Fatalf("first sweep events = %#v, want one turn_heartbeat", events)
	}
	if !strings.Contains(events[0].PayloadJSON, `"run_id":"run-hb"`) ||
		!strings.Contains(events[0].PayloadJSON, `"session_key":"sess-hb"`) {
		t.Fatalf("payload %s missing run/session evidence", events[0].PayloadJSON)
	}
	if strings.Contains(events[0].PayloadJSON, `"activity_id"`) {
		t.Fatalf("payload %s must not carry retired activity evidence", events[0].PayloadJSON)
	}

	events, err = f.svc.taskHealthSweep(ctx, f.rootID, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("second sweep events = %d, want 0 in same anchor", len(events))
	}

	f.svc.NoteSessionTurnOutput(ctx, f.rootID, "sess-hb", now.Add(29*time.Minute))
	events, err = f.svc.taskHealthSweep(ctx, f.rootID, now.Add(30*time.Minute))
	if err != nil {
		t.Fatalf("third sweep: %v", err)
	}
	if len(events) != 1 || events[0].Kind != RouterEventTurnHeartbeat {
		t.Fatalf("third sweep events = %#v, want next heartbeat", events)
	}
}

func TestHeartbeatEventMapsToTrigger(t *testing.T) {
	trigger, kind := routerTriggerForEvent(RouterEvent{Kind: RouterEventTurnHeartbeat, TaskID: "task-hb"})
	if kind != RouterTriggerTurnHeartbeat || trigger.Kind != RouterTriggerTurnHeartbeat {
		t.Fatalf("heartbeat mapping = %#v / %q", trigger, kind)
	}
}

// 显式发起的 Workflow Run 把共享会话写在 runflows.session_key，任务主会话
// 仍是空的。巡检必须把这条会话算进「任务还在跑」，否则会每 5 分钟判一次孤儿。
func TestTaskHealthSweepTreatsRunflowSessionAsLive(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f := newTaskHealthFixture(t, "task-run-live", StatusRunning, "")
	if _, err := f.store.db.ExecContext(ctx, `
INSERT INTO runflows (id, task_id, graph_json, created_at, updated_at)
VALUES ('run-live', ?, '{}', '2026-11-22T11:00:00Z', '2026-11-22T11:00:00Z')`, f.taskID); err != nil {
		t.Fatalf("insert run: %v", err)
	}
	if _, err := f.store.SetRunflowSessionKey(ctx, "run-live", "sess-run"); err != nil {
		t.Fatalf("SetRunflowSessionKey: %v", err)
	}
	f.svc.SetSessionRunningProbe(func(key string) bool { return key == "sess-run" })

	if _, err := f.svc.taskHealthSweep(ctx, f.rootID, now); err != nil {
		t.Fatalf("taskHealthSweep: %v", err)
	}
	if events := f.events(t); len(events) != 0 {
		t.Fatalf("Run 会话还在回话，不该判孤儿：%+v", events)
	}
}

func TestTaskHealthSweepEmitsStalledTurnOncePerBucket(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f := newTaskHealthFixture(t, "task-stall", StatusRunning, "sess-stall")
	// G-WTQ 退役：在飞回合的证据是 running 节点行，不再是有回复活动行。
	f.insertRunningNode(t, "run-stall", "node-stall", "sess-stall", now.Add(-30*time.Minute))
	// 水位停在 12 分钟前：回合在飞，但一个字节都没再吐。
	f.svc.NoteSessionTurnOutput(ctx, f.rootID, "sess-stall", now.Add(-12*time.Minute))

	if _, err := f.svc.taskHealthSweep(ctx, f.rootID, now); err != nil {
		t.Fatalf("taskHealthSweep: %v", err)
	}
	events := f.events(t)
	if len(events) != 1 || events[0].Kind != RouterEventTurnStalled {
		t.Fatalf("events = %+v, want one turn_stalled", events)
	}
	payload := events[0].PayloadJSON
	for _, want := range []string{`"session_key":"sess-stall"`, `"task_id":"task-stall"`, `"since":"2026-11-22T11:30:00Z"`} {
		if !strings.Contains(payload, want) {
			t.Fatalf("payload %s missing %s", payload, want)
		}
	}
	if strings.Contains(payload, `"activity_id"`) {
		t.Fatalf("payload %s must not carry retired activity evidence", payload)
	}

	// 同一现场、下一个拍（1 分钟后）：5 分钟桶内不重复报。
	if _, err := f.svc.taskHealthSweep(ctx, f.rootID, now.Add(time.Minute)); err != nil {
		t.Fatalf("taskHealthSweep again: %v", err)
	}
	if got := len(f.events(t)); got != 1 {
		t.Fatalf("events after re-sweep = %d, want 1 (bucket dedupe)", got)
	}

	// 过了桶边界、现场依旧：再报一条。
	if _, err := f.svc.taskHealthSweep(ctx, f.rootID, now.Add(6*time.Minute)); err != nil {
		t.Fatalf("taskHealthSweep next bucket: %v", err)
	}
	if got := len(f.events(t)); got != 2 {
		t.Fatalf("events after next bucket = %d, want 2", got)
	}
}

func TestTaskHealthSweepEmitsOrphanedTask(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f := newTaskHealthFixture(t, "task-orphan", StatusRunning, "sess-gone")

	if _, err := f.svc.taskHealthSweep(ctx, f.rootID, now); err != nil {
		t.Fatalf("taskHealthSweep: %v", err)
	}
	events := f.events(t)
	if len(events) != 1 || events[0].Kind != RouterEventTaskOrphaned {
		t.Fatalf("events = %+v, want one task_orphaned", events)
	}
	if !strings.Contains(events[0].PayloadJSON, `"session_key":"sess-gone"`) {
		t.Fatalf("payload %s missing session key", events[0].PayloadJSON)
	}
}

func TestTaskHealthSweepLeavesHealthyTasksAlone(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

	// 在跑且有新鲜产出。
	fresh := newTaskHealthFixture(t, "task-fresh", StatusRunning, "sess-fresh")
	fresh.insertRunningNode(t, "run-fresh", "node-fresh", "sess-fresh", now.Add(-5*time.Minute))
	fresh.svc.NoteSessionTurnOutput(ctx, fresh.rootID, "sess-fresh", now.Add(-time.Minute))

	// 在跑但底下有 open 节点：引擎随时会推进，不算孤儿。
	open := newTaskHealthFixture(t, "task-open", StatusRunning, "sess-open")
	open.insertOpenNode(t, "run-open", "nr-open")

	// waiting_user 且空闲：什么都不用做。
	idle := newTaskHealthFixture(t, "task-idle", StatusPending, "sess-idle")

	for _, f := range []*taskHealthFixture{fresh, open, idle} {
		if _, err := f.svc.taskHealthSweep(ctx, f.rootID, now); err != nil {
			t.Fatalf("taskHealthSweep %s: %v", f.taskID, err)
		}
		if events := f.events(t); len(events) != 0 {
			t.Fatalf("%s produced %+v, want no health events", f.taskID, events)
		}
	}
}

// 巡检只能陈述「输出水位空闲」这一事实：长时间没有新 stream frame 不等于执行
// 停止（#152 在提示「可能卡住」后又完成了 198 次工具调用）。措辞必须给 Router
// 足够准确的证据，而不是诱导它宣告卡死。
func TestTurnStalledWordingReportsWatermarkNotFailure(t *testing.T) {
	lines := routerEventHealthUnverified(RouterEvent{
		Kind:        RouterEventTurnStalled,
		PayloadJSON: `{"stalled_for_ms":750000,"replying":true}`,
	})
	if len(lines) != 1 {
		t.Fatalf("lines = %d, want 1", len(lines))
	}
	line := lines[0]
	for _, want := range []string{
		"output watermark idle",
		"no new stream output",
		"not evidence that execution stopped",
		"session probe still reports it as replying",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("line = %q, missing %q", line, want)
		}
	}
	for _, banned := range []string{"is stuck", "may be stuck", "has stopped"} {
		if strings.Contains(line, banned) {
			t.Fatalf("line = %q, must not claim %q", line, banned)
		}
	}
}
