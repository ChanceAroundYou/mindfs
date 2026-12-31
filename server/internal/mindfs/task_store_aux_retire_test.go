package mindfs

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// G-WTQ：任务行的 aux 徽标列整体退役（TaskAuxFlags 删除）。last_error 成为
// 任务唯一错误字段；旧库的 aux_session_error 在迁移里先折叠进 last_error 再删列。

var retiredAuxColumns = []string{
	"aux_ask_user_waiting", "aux_has_plan", "aux_has_todos", "aux_has_task", "aux_session_error",
}

func assertAuxColumnsGone(t *testing.T, store *TaskStore) {
	t.Helper()
	for _, col := range retiredAuxColumns {
		var n int
		if err := store.db.QueryRow(
			`SELECT COUNT(*) FROM pragma_table_info('tasks') WHERE name = ?`, col).Scan(&n); err != nil {
			t.Fatalf("pragma_table_info(%s): %v", col, err)
		}
		if n != 0 {
			t.Fatalf("tasks.%s 仍在（G-WTQ 应已退役）", col)
		}
	}
}

func TestTaskStoreRetiresAuxFlagColumns(t *testing.T) {
	ctx := context.Background()
	store := newArchiveStore(t)
	assertAuxColumnsGone(t, store)

	task := seedArchiveTask(t, store, "aux-retire", StatusPending, time.Now().UTC(), "")
	task.LastError = "boom"
	if err := store.UpdateTask(ctx, task); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	got, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.LastError != "boom" {
		t.Fatalf("last_error = %q, want boom", got.LastError)
	}
	assertAuxColumnsGone(t, store)
}

// TestLegacyAuxSessionErrorFoldsIntoLastError 钉住旧库兼容：带 aux 列、没有
// last_error 的旧任务库，迁移后 aux_session_error 折叠进 last_error、aux 列删除，
// 任务照常可读。task_type 显式写成 conversation，避免被阶段转换改写。
func TestLegacyAuxSessionErrorFoldsIntoLastError(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv(TestTaskDBDirEnv, "")
	configHome := filepath.Join(tmp, "xdg")
	t.Setenv("XDG_CONFIG_HOME", configHome)
	dbPath := filepath.Join(configHome, "mindfs", "mindfs-tasks.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	const legacyDDL = `
CREATE TABLE tasks (
	id TEXT PRIMARY KEY,
	task_number INTEGER NOT NULL DEFAULT 0,
	root_id TEXT NOT NULL,
	task_template_id TEXT NOT NULL,
	task_template_name TEXT NOT NULL,
	template_snapshot_json TEXT NOT NULL,
	create_worktree INTEGER NOT NULL DEFAULT 0,
	worktree_branch_mode TEXT NOT NULL DEFAULT '',
	worktree_branch TEXT NOT NULL DEFAULT '',
	current_stage_index INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'pending',
	scheduler_admitted INTEGER NOT NULL DEFAULT 0,
	main_session_key TEXT NOT NULL DEFAULT '',
	result_summary TEXT NOT NULL DEFAULT '',
	worktree_root_id TEXT NOT NULL DEFAULT '',
	worktree_path TEXT NOT NULL DEFAULT '',
	worktree_built INTEGER NOT NULL DEFAULT 0,
	aux_ask_user_waiting INTEGER NOT NULL DEFAULT 0,
	aux_has_plan INTEGER NOT NULL DEFAULT 0,
	aux_has_todos INTEGER NOT NULL DEFAULT 0,
	aux_has_task INTEGER NOT NULL DEFAULT 0,
	aux_session_error TEXT NOT NULL DEFAULT '',
	labels_json TEXT NOT NULL DEFAULT '[]',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	completed_at TEXT NOT NULL DEFAULT '',
	archived_at TEXT NOT NULL DEFAULT '',
	archive_dismissed_at TEXT NOT NULL DEFAULT ''
);`
	if _, err := raw.ExecContext(context.Background(), legacyDDL); err != nil {
		t.Fatalf("legacy DDL: %v", err)
	}
	if _, err := raw.ExecContext(context.Background(),
		`INSERT INTO tasks (id, root_id, task_template_id, task_template_name, template_snapshot_json, status,
		  created_at, updated_at, aux_has_plan, aux_session_error)
		 VALUES ('legacy-1', 'root', '', '', '', 'pending',
		  '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 1, '{"message":"old boom"}')`); err != nil {
		t.Fatalf("legacy insert: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := NewTaskStore(fs.NewRootInfo("root", "root", filepath.Join(tmp, "r")))
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	got, err := store.GetTask(context.Background(), "legacy-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.LastError != `{"message":"old boom"}` {
		t.Fatalf("last_error = %q, want folded aux_session_error", got.LastError)
	}
	assertAuxColumnsGone(t, store)
}
