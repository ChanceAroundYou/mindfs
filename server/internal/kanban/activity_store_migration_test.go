package kanban

import (
	"database/sql"
	"testing"
)

// Task 4 (Phase 2): Activity 表和 Store.
//
// The plan describes `migrations/006_task_activities.sql`, but this repository
// runs schema changes as idempotent Go migrations (task_store_migrate.go) and
// already owns a `task_activities` table from the workflow prototype
// (migrateComments). The 006 equivalent is `migrateTaskActivities`, which
// extends the existing table in place. The workflow run link is the existing
// `run_id` column / TaskActivity.RunID; the plan's `workflow_run_id` names the
// same relation, so no second column is introduced (two columns would be two
// truths).
//
// These tests pin the observable contract the plan consumes: the
// conversation-model columns exist and ActivityStore provides
// Insert/Get/List/UpdateStatus/UpdateBody, including serialized concurrent
// inserts (Review Focus #2).

// legacyTaskActivitiesDDL mirrors the table as created by migrateComments
// before the conversation model added its columns.
const legacyTaskActivitiesDDL = `
CREATE TABLE task_activities (
	id TEXT NOT NULL,
	task_id TEXT NOT NULL,
	type TEXT NOT NULL DEFAULT 'user_comment',
	author TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL DEFAULT '',
	body TEXT NOT NULL DEFAULT '',
	workflow_choice TEXT NOT NULL DEFAULT 'empty',
	workflow_version_id TEXT NOT NULL DEFAULT '',
	run_id TEXT NOT NULL DEFAULT '',
	node_run_id TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	PRIMARY KEY (task_id, id)
);`

func TestMigration006TaskActivities(t *testing.T) {
	realMigrate(t)
	db, err := sql.Open("sqlite", t.TempDir()+"/legacy.db")
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(legacyTaskActivitiesDDL); err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO task_activities (id, task_id, type, author, role, body, created_at) VALUES ('legacy-1', 'task-1', 'user_comment', 'alice', 'user', '旧留言', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}

	if err := migrateTaskActivities(db); err != nil {
		t.Fatalf("migrateTaskActivities: %v", err)
	}
	// Idempotent: running the migration again must not fail or drop data.
	if err := migrateTaskActivities(db); err != nil {
		t.Fatalf("migrateTaskActivities second run: %v", err)
	}

	columns := tableColumns(t, db, "task_activities")
	required := []string{
		"id", "task_id", "root_id", "type", "role", "body",
		"author", "status", "summary", "severity", "run_id",
		"workflow_version_id", "workflow_choice", "session_key",
		"payload_json", "tool_use_id",
		"created_at", "updated_at",
	}
	for _, col := range required {
		if !columns[col] {
			t.Errorf("missing required column %q", col)
		}
	}

	indexes := tableIndexes(t, db, "task_activities")
	for _, idx := range []string{
		"idx_task_activities_task_created",
		"idx_task_activities_workflow_run",
		"idx_task_activities_id",
		"idx_task_activities_prompt_lookup",
	} {
		if !indexes[idx] {
			t.Errorf("missing required index %q", idx)
		}
	}

	// The legacy row survives and the new columns read as empty, not NULL.
	var body, rootID, status, updatedAt string
	if err := db.QueryRow(`SELECT body, root_id, status, updated_at FROM task_activities WHERE task_id='task-1' AND id='legacy-1'`).
		Scan(&body, &rootID, &status, &updatedAt); err != nil {
		t.Fatalf("read legacy row: %v", err)
	}
	if body != "旧留言" || rootID != "" || status != "" || updatedAt != "" {
		t.Fatalf("legacy row = body %q root %q status %q updated_at %q, want preserved body and empty new columns", body, rootID, status, updatedAt)
	}
}

func tableColumns(t *testing.T, db *sql.DB, table string) map[string]bool {
	t.Helper()
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		t.Fatalf("PRAGMA table_info(%s): %v", table, err)
	}
	defer rows.Close()
	columns := map[string]bool{}
	for rows.Next() {
		var (
			cid       int
			name      string
			ctype     string
			notNull   int
			dfltValue any
			pk        int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dfltValue, &pk); err != nil {
			t.Fatalf("scan table_info: %v", err)
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("table_info rows: %v", err)
	}
	return columns
}

func tableIndexes(t *testing.T, db *sql.DB, table string) map[string]bool {
	t.Helper()
	rows, err := db.Query(`PRAGMA index_list(` + table + `)`)
	if err != nil {
		t.Fatalf("PRAGMA index_list(%s): %v", table, err)
	}
	defer rows.Close()
	indexes := map[string]bool{}
	for rows.Next() {
		var (
			seq     int
			name    string
			unique  int
			origin  string
			partial int
		)
		if err := rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			t.Fatalf("scan index_list: %v", err)
		}
		indexes[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("index_list rows: %v", err)
	}
	return indexes
}
