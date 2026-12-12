package kanban

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"mindfs/server/internal/fs"
)

// 行为 3：关闭 TaskStore 后重开（新连接、再次启动迁移）事件仍在、状态不变；
// 迁移再跑一次不改历史行。
func TestRouterEventSurvivesReopenAndMigrationRerun(t *testing.T) {
	realMigrate(t)
	dir := t.TempDir()
	root := fs.NewRootInfo("root", "root", dir)
	ctx := context.Background()

	tasks, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	store := NewRouterStore(tasks.db)
	done := mustInsertRouterEvent(t, store, baseRouterEvent(RouterEventRunFailed, "run-1"))
	if _, err := store.ClaimEvent(ctx, done.ID, "worker-a"); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if err := store.CompleteEvent(ctx, done.ID, RouterEventDone, ""); err != nil {
		t.Fatalf("complete done: %v", err)
	}
	mustInsertRouterEvent(t, store, baseRouterEvent(RouterEventGateWaiting, "node-1:1"))
	if err := tasks.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	reopened, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("reopen NewTaskStore: %v", err)
	}
	defer reopened.Close()
	store2 := NewRouterStore(reopened.db)
	events, err := store2.ListEventsByTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListEventsByTask after reopen: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events after reopen = %d, want 2", len(events))
	}
	byID := map[string]RouterEvent{}
	for _, ev := range events {
		byID[ev.ID] = ev
	}
	if byID[done.ID].Status != RouterEventDone || byID[done.ID].CompletedAt.IsZero() {
		t.Fatalf("done row after reopen = %+v", byID[done.ID])
	}

	if err := migrateRouterEventTable(reopened.db); err != nil {
		t.Fatalf("migration rerun: %v", err)
	}
	after, err := store2.ListEventsByTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("list after migration rerun: %v", err)
	}
	if len(after) != 2 || after[0].ID != events[0].ID || after[1].ID != events[1].ID {
		t.Fatalf("migration rerun changed history rows: %+v", after)
	}
	if byID[done.ID].PayloadJSON != `{"summary":"ok"}` {
		t.Fatalf("payload changed: %q", byID[done.ID].PayloadJSON)
	}
}

// 行为 8：旧库（无 router_events）上迁移可重复执行，且不改历史行。
// 旧库用一个裸 sql.DB 建模：TaskStore 打开时就会跑 migrateSchema（含本迁移），
// 那样已经证明不了「旧库首次迁移」这条路径。
func TestRouterEventMigrationRepeatableOnOldDatabase(t *testing.T) {
	realMigrate(t)
	db, err := sql.Open("sqlite", t.TempDir()+"/old.db")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer db.Close()

	var name string
	err = db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='router_events'`).Scan(&name)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old database already has router_events (err=%v); migration must be the only creator", err)
	}
	if err := migrateRouterEventTable(db); err != nil {
		t.Fatalf("first migration: %v", err)
	}
	store := NewRouterStore(db)
	ev := mustInsertRouterEvent(t, store, baseRouterEvent(RouterEventStartupReconcile, "run-1"))
	if err := migrateRouterEventTable(db); err != nil {
		t.Fatalf("second migration: %v", err)
	}
	rows, err := store.ListEventsByTask(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("ListEventsByTask: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != ev.ID || rows[0].Status != RouterEventPending {
		t.Fatalf("history after second migration = %+v", rows)
	}
}

// 行为 N：旧行落库时的空信封保持原样，所有读路径按 Kind 补回 schema/category/subtype。
func TestRouterEventLegacyRowsGetEnvelopeDefaultsOnRead(t *testing.T) {
	realMigrate(t)
	store := newRouterEventStore(t)
	ctx := context.Background()
	kinds := []RouterEventKind{RouterEventTurnSettled, RouterEventRunFailed}
	for _, kind := range kinds {
		mustInsertRouterEvent(t, store, baseRouterEvent(kind, string(kind)))
	}
	assertDefaults := func(where string, events []RouterEvent, wantKinds []RouterEventKind, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", where, err)
		}
		if len(events) != len(wantKinds) {
			t.Fatalf("%s returned %d rows, want %d", where, len(events), len(wantKinds))
		}
		byKind := make(map[RouterEventKind]RouterEvent, len(events))
		for _, ev := range events {
			byKind[ev.Kind] = ev
		}
		for _, kind := range wantKinds {
			ev, ok := byKind[kind]
			if !ok {
				t.Fatalf("%s missing %s", where, kind)
			}
			if ev.EventSchema != "router.event/v1" || ev.Category != "lifecycle" || ev.Subtype != string(kind) {
				t.Fatalf("%s %s envelope = %q/%q/%q", where, kind, ev.EventSchema, ev.Category, ev.Subtype)
			}
		}
	}
	pending, err := store.ListPendingEvents(ctx, 10)
	assertDefaults("ListPendingEvents", pending, kinds, err)
	byTask, err := store.ListEventsByTask(ctx, "task-1")
	assertDefaults("ListEventsByTask", byTask, kinds, err)
	for _, kind := range kinds {
		ev, err := store.eventByUniqueKey(ctx, RouterEventUniqueKey("task-1", "run-1", kind, string(kind)))
		assertDefaults("eventByUniqueKey("+string(kind)+")", []RouterEvent{ev}, []RouterEventKind{kind}, err)
	}

	// 兼容读取不能回写：磁盘上的旧行仍然保持空信封。
	var schema, category, subtype string
	key := RouterEventUniqueKey("task-1", "run-1", RouterEventTurnSettled, string(RouterEventTurnSettled))
	if err := store.db.QueryRowContext(ctx, `SELECT event_schema, category, subtype FROM router_events WHERE unique_key = ?`, key).
		Scan(&schema, &category, &subtype); err != nil {
		t.Fatalf("read raw legacy row: %v", err)
	}
	if schema != "" || category != "" || subtype != "" {
		t.Fatalf("legacy row envelope = %q/%q/%q, want blank on disk", schema, category, subtype)
	}
}
