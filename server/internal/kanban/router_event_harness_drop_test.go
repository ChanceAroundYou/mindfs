package kanban

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"mindfs/server/internal/fs"
)

// G-WTN 第二半：router_events.harness 也退役。节点行不再回填它，新行一律空，
// 所以删列前只看列里有没有非空值 —— 有值才写快照。
func TestRouterEventHarnessDropSnapshotsOnlyWhenValuesExist(t *testing.T) {
	realMigrate(t)
	dir := t.TempDir()
	t.Setenv(TestTaskDBDirEnv, dir)
	root := fs.NewRootInfo("root-event-harness-drop", "root-event-harness-drop", dir)

	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	path, err := taskDBPath(root)
	if err != nil {
		t.Fatalf("taskDBPath: %v", err)
	}
	if _, err := store.db.Exec(`ALTER TABLE router_events ADD COLUMN harness TEXT NOT NULL DEFAULT ''`); err != nil {
		t.Fatalf("re-add legacy column: %v", err)
	}
	seed := `INSERT INTO router_events(id,root_id,task_id,run_id,kind,instance_key,unique_key,status,harness,created_at,updated_at) ` +
		`VALUES('revt-legacy','root-event-harness-drop','task-1','run-1','turn_settled','inst-1','uniq-1','done','codex','2026-12-18T00:00:00Z','2026-12-18T00:00:00Z')`
	if _, err := store.db.Exec(seed); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}
	if _, err := store.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	migrated, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("reopen after migration: %v", err)
	}
	defer func() { _ = migrated.Close() }()

	if columnExists(migrated.db, "router_events", "harness") {
		t.Fatal("harness column must be gone after migration")
	}
	backup := path + ".pre-event-harness-drop"
	if _, err := os.Stat(backup); err != nil {
		t.Fatalf("backup snapshot missing: %v", err)
	}
	snap, err := sql.Open("sqlite", backup)
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer func() { _ = snap.Close() }()
	if !columnExists(snap, "router_events", "harness") {
		t.Fatal("backup must predate the drop and still carry the harness column")
	}
	var kept string
	if err := snap.QueryRow(`SELECT harness FROM router_events WHERE id='revt-legacy'`).Scan(&kept); err != nil {
		t.Fatalf("backup row: %v", err)
	}
	if kept != "codex" {
		t.Fatalf("backup harness = %q, want codex", kept)
	}
	var events int
	if err := migrated.db.QueryRow(`SELECT COUNT(*) FROM router_events`).Scan(&events); err != nil {
		t.Fatalf("count after migration: %v", err)
	}
	if events != 1 {
		t.Fatalf("rows after migration = %d, want 1 (drop must not lose rows)", events)
	}
	if err := migrated.dropRouterEventHarness(); err != nil {
		t.Fatalf("second migration pass: %v", err)
	}
}

// 列全空时不写快照：本机上这两列实测都是空的，每台节点白占一份几十 MB 的副本
// 没有意义。但列必须照样删掉。
func TestRouterEventHarnessDropSkipsBackupWhenColumnIsEmpty(t *testing.T) {
	realMigrate(t)
	dir := t.TempDir()
	t.Setenv(TestTaskDBDirEnv, dir)
	root := fs.NewRootInfo("root-event-harness-empty", "root-event-harness-empty", dir)

	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	path, err := taskDBPath(root)
	if err != nil {
		t.Fatalf("taskDBPath: %v", err)
	}
	if _, err := store.db.Exec(`ALTER TABLE router_events ADD COLUMN harness TEXT NOT NULL DEFAULT ''`); err != nil {
		t.Fatalf("re-add legacy column: %v", err)
	}
	seed := `INSERT INTO router_events(id,root_id,task_id,run_id,kind,instance_key,unique_key,status,created_at,updated_at) ` +
		`VALUES('revt-empty','root-event-harness-empty','task-1','run-1','turn_settled','inst-1','uniq-1','done','2026-12-18T00:00:00Z','2026-12-18T00:00:00Z')`
	if _, err := store.db.Exec(seed); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}
	if _, err := store.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	migrated, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("reopen after migration: %v", err)
	}
	defer func() { _ = migrated.Close() }()

	if columnExists(migrated.db, "router_events", "harness") {
		t.Fatal("harness column must be gone after migration")
	}
	if _, err := os.Stat(path + ".pre-event-harness-drop"); err == nil {
		t.Fatal("no snapshot should be written when every value is empty")
	}
	matches, err := filepath.Glob(path + ".pre-*")
	if err != nil {
		t.Fatalf("glob backups: %v", err)
	}
	if len(matches) != 0 {
		t.Fatalf("unexpected backups: %v", matches)
	}
	var events int
	if err := migrated.db.QueryRow(`SELECT COUNT(*) FROM router_events`).Scan(&events); err != nil {
		t.Fatalf("count after migration: %v", err)
	}
	if events != 1 {
		t.Fatalf("rows after migration = %d, want 1", events)
	}
}

// 事件账本的读写路径不再带 harness：投影出来的 segment / turn 也没有这一档。
func TestRouterProjectionCarriesNoHarness(t *testing.T) {
	store := newRouterEventStore(t)
	ev := baseRouterEvent(RouterEventTurnSettled, "turn-no-harness")
	ev.Agent = "claude"
	ev.Model = "sonnet"
	got := mustInsertRouterEvent(t, store, ev)
	if got.Agent != "claude" || got.Model != "sonnet" {
		t.Fatalf("inserted event = %+v, want agent/model intact", got)
	}
}
