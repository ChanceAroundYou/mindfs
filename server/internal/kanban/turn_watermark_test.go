package kanban

import (
	"context"
	"testing"
	"time"
)

// W3-1：会话回合的输出水位。
//
// 它回答的问题是「这一轮真的还在吐内容吗」。会话探针只能说「harness 还在回包」，
// 挂死的回合探针照样报在跑；水位是唯一能区分「慢」与「卡住」的证据。

func TestTurnWatermarkAdvancesOnOutputFrames(t *testing.T) {
	svc, root := newTestService(t, nil)
	ctx := context.Background()
	first := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)

	if _, ok := svc.SessionTurnWatermark(root.ID, "sess-a"); ok {
		t.Fatal("watermark known before any frame")
	}
	svc.NoteSessionTurnOutput(ctx, root.ID, "sess-a", first)
	got, ok := svc.SessionTurnWatermark(root.ID, "sess-a")
	if !ok {
		t.Fatal("watermark unknown right after a frame")
	}
	if !got.Equal(first) {
		t.Fatalf("watermark = %v, want %v", got, first)
	}

	later := first.Add(2 * time.Minute)
	svc.NoteSessionTurnOutput(ctx, root.ID, "sess-a", later)
	got, ok = svc.SessionTurnWatermark(root.ID, "sess-a")
	if !ok || !got.Equal(later) {
		t.Fatalf("watermark after second frame = %v (known=%v), want %v", got, ok, later)
	}

	// 水位按会话隔离：别的会话的帧不能算这一轮的产出。
	if _, ok := svc.SessionTurnWatermark(root.ID, "sess-b"); ok {
		t.Fatal("watermark leaked across sessions")
	}
}

func TestTurnWatermarkUnknownWhenProcessHasNotSeenFrames(t *testing.T) {
	svc, root := newTestService(t, nil)
	ctx := context.Background()
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("task store: %v", err)
	}
	seedTask(t, store, "task-wm", StatusRunning)
	// 库里躺着重启前那个进程写的旧水位：它证明「有过产出」，但不能证明「现在还在产出」。
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO task_activities (id, task_id, root_id, type, role, status, session_key, created_at, updated_at, last_output_at)
VALUES ('act-old', 'task-wm', ?, 'agent_reply', 'assistant', ?, 'sess-old', '2026-11-22T08:00:00Z', '2026-11-22T08:00:00Z', '2026-11-22T08:00:00Z')`,
		root.ID, ActivityStatusRunning); err != nil {
		t.Fatalf("insert activity: %v", err)
	}

	if got, ok := svc.SessionTurnWatermark(root.ID, "sess-old"); ok {
		t.Fatalf("watermark = %v, want unknown: a restart must not turn a stale stamp into a stall verdict", got)
	}
}

func TestTurnWatermarkClearedWhenTurnSettles(t *testing.T) {
	svc, root := newTestService(t, nil)
	ctx := context.Background()
	svc.NoteSessionTurnOutput(ctx, root.ID, "sess-c", time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC))
	if _, ok := svc.SessionTurnWatermark(root.ID, "sess-c"); !ok {
		t.Fatal("watermark unknown before clear")
	}
	svc.ClearSessionTurnWatermark(root.ID, "sess-c")
	if _, ok := svc.SessionTurnWatermark(root.ID, "sess-c"); ok {
		t.Fatal("watermark survived turn settle")
	}
}

// TestTurnWatermarkFlushesOnlyToRunflowNodeRows 钉住 G-WTQ 退役后的落库去向：
// 水位只写运行节点行；遗留回复行不再被写（它的旧水位保持原样，只作历史诊断）。
func TestTurnWatermarkFlushesOnlyToRunflowNodeRows(t *testing.T) {
	svc, root := newTestService(t, nil)
	ctx := context.Background()
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("task store: %v", err)
	}
	seedTask(t, store, "task-flush", StatusRunning)
	stamp := time.Date(2026, 11, 22, 11, 30, 0, 0, time.UTC)
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO task_activities (id, task_id, root_id, type, role, status, session_key, created_at, updated_at)
VALUES ('act-live', 'task-flush', ?, 'agent_reply', 'assistant', ?, 'sess-flush', '2026-11-22T11:00:00Z', '2026-11-22T11:00:00Z')`,
		root.ID, ActivityStatusRunning); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO runflows (id, task_id, graph_json, created_at, updated_at)
VALUES ('run-flush', 'task-flush', '{}', '2026-11-22T11:00:00Z', '2026-11-22T11:00:00Z')`); err != nil {
		t.Fatalf("insert run: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO runflow_nodes (id, run_id, node_id, session_key, status, created_at, updated_at)
VALUES ('nr-flush', 'run-flush', 'agent1', 'sess-flush', ?, '2026-11-22T11:00:00Z', '2026-11-22T11:00:00Z')`,
		RunflowNodeRunning); err != nil {
		t.Fatalf("insert node run: %v", err)
	}

	svc.NoteSessionTurnOutput(ctx, root.ID, "sess-flush", stamp)

	var activityStamp, nodeStamp string
	if err := store.db.QueryRowContext(ctx,
		`SELECT last_output_at FROM task_activities WHERE id = 'act-live'`).Scan(&activityStamp); err != nil {
		t.Fatalf("read activity stamp: %v", err)
	}
	if err := store.db.QueryRowContext(ctx,
		`SELECT last_output_at FROM runflow_nodes WHERE id = 'nr-flush'`).Scan(&nodeStamp); err != nil {
		t.Fatalf("read node run stamp: %v", err)
	}
	want := stamp.Format(time.RFC3339Nano)
	if activityStamp != "" {
		t.Fatalf("activity last_output_at = %q, want untouched by the retired flush", activityStamp)
	}
	if nodeStamp != want {
		t.Fatalf("node run last_output_at = %q, want %q", nodeStamp, want)
	}
}

// 工具调用间隙没有帧，30s/20 帧的节流不会触发；内存里的水位比库新时，由定时兜底
// 补写一次。它只修诊断证据，不改变任何状态机判定。
func TestTurnWatermarkQuietFlushCatchesUpAfterToolGap(t *testing.T) {
	svc, root := newTestService(t, nil)
	ctx := context.Background()
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("task store: %v", err)
	}
	seedTask(t, store, "task-quiet", StatusRunning)
	// G-WTQ 退役后水位只落运行节点行；兜底补写的证据也在这里读。
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO runflows (id, task_id, graph_json, created_at, updated_at)
VALUES ('run-quiet', 'task-quiet', '{}', '2026-11-22T12:00:00Z', '2026-11-22T12:00:00Z')`); err != nil {
		t.Fatalf("insert run: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO runflow_nodes (id, run_id, node_id, session_key, status, created_at, updated_at)
VALUES ('nr-quiet', 'run-quiet', 'agent1', 'sess-quiet', ?, '2026-11-22T12:00:00Z', '2026-11-22T12:00:00Z')`,
		RunflowNodeRunning); err != nil {
		t.Fatalf("insert node run: %v", err)
	}
	readStamp := func() string {
		var stamp string
		if err := store.db.QueryRowContext(ctx,
			`SELECT last_output_at FROM runflow_nodes WHERE id = 'nr-quiet'`).Scan(&stamp); err != nil {
			t.Fatalf("read stamp: %v", err)
		}
		return stamp
	}

	base := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	svc.NoteSessionTurnOutput(ctx, root.ID, "sess-quiet", base)
	if got, want := readStamp(), base.Format(time.RFC3339Nano); got != want {
		t.Fatalf("first frame stamp = %q, want %q", got, want)
	}

	gap := base.Add(10 * time.Second)
	svc.NoteSessionTurnOutput(ctx, root.ID, "sess-quiet", gap)
	if got, want := readStamp(), base.Format(time.RFC3339Nano); got != want {
		t.Fatalf("stamp inside the 30s window = %q, want %q", got, want)
	}

	// 30s 未到：兜底不动。
	if n := svc.FlushQuietSessionTurnWatermarks(ctx, base.Add(15*time.Second)); n != 0 {
		t.Fatalf("quiet flush inside interval = %d writes, want 0", n)
	}
	// 过了 30s：把内存里的 gap 补进库。
	if n := svc.FlushQuietSessionTurnWatermarks(ctx, base.Add(31*time.Second)); n != 1 {
		t.Fatalf("quiet flush after interval = %d writes, want 1", n)
	}
	if got, want := readStamp(), gap.Format(time.RFC3339Nano); got != want {
		t.Fatalf("stamp after quiet flush = %q, want %q", got, want)
	}
	// 没有新帧时不重复写。
	if n := svc.FlushQuietSessionTurnWatermarks(ctx, base.Add(62*time.Second)); n != 0 {
		t.Fatalf("quiet flush without new output = %d writes, want 0", n)
	}
}
