package kanban

import (
	"database/sql"
	"os"
	"testing"

	"mindfs/server/internal/fs"
)

func columnExists(db *sql.DB, table, column string) bool {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// G-WTN: the harness column is gone from workflow_node_runs. Deleting it is
// irreversible, so the migration snapshots the DB with VACUUM INTO on the
// persistent disk (next to the DB file) before dropping.
func TestHarnessColumnDropBacksUpBeforeDeleting(t *testing.T) {
	realMigrate(t)
	dir := t.TempDir()
	t.Setenv(TestTaskDBDirEnv, dir)
	root := fs.NewRootInfo("root-harness-drop", "root-harness-drop", dir)

	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	path, err := taskDBPath(root)
	if err != nil {
		t.Fatalf("taskDBPath: %v", err)
	}
	if _, err := store.db.Exec(`ALTER TABLE workflow_node_runs ADD COLUMN harness TEXT NOT NULL DEFAULT ''`); err != nil {
		t.Fatalf("re-add legacy column: %v", err)
	}
	seed := `INSERT INTO workflow_node_runs(id,run_id,node_id,attempt,agent,harness,model,status,created_at,updated_at) ` +
		`VALUES('nr-legacy','run-1','a',1,'claude','claude','sonnet','success','2026-12-18T00:00:00Z','2026-12-18T00:00:00Z')`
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

	if columnExists(migrated.db, "workflow_node_runs", "harness") {
		t.Fatal("harness column must be gone after migration")
	}
	backup := path + ".pre-harness-drop"
	if _, err := os.Stat(backup); err != nil {
		t.Fatalf("backup snapshot missing: %v", err)
	}
	snap, err := sql.Open("sqlite", backup)
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer func() { _ = snap.Close() }()
	if !columnExists(snap, "workflow_node_runs", "harness") {
		t.Fatal("backup must predate the drop and still carry the harness column")
	}
	var kept string
	if err := snap.QueryRow(`SELECT agent FROM workflow_node_runs WHERE id='nr-legacy'`).Scan(&kept); err != nil {
		t.Fatalf("backup row: %v", err)
	}
	if kept != "claude" {
		t.Fatalf("backup agent = %q, want claude", kept)
	}
	var runs int
	if err := migrated.db.QueryRow(`SELECT COUNT(*) FROM workflow_node_runs`).Scan(&runs); err != nil {
		t.Fatalf("count after migration: %v", err)
	}
	if runs != 1 {
		t.Fatalf("rows after migration = %d, want 1 (drop must not lose rows)", runs)
	}

	// 迁移幂等：再来一次不报错。
	if err := migrated.dropWorkflowNodeRunHarness(); err != nil {
		t.Fatalf("second migration pass: %v", err)
	}
}
