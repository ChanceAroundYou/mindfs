package kanban

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	_ "modernc.org/sqlite"
)

// legacyContinueRequestsDDL mirrors the narrow table migrateComments created
// before the canonical DDL moved to schema.go (A1: request_id 主键，A3 富列后来 ALTER)。
const legacyContinueRequestsDDL = `
CREATE TABLE IF NOT EXISTS continue_requests (
	request_id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL,
	comment_id TEXT NOT NULL,
	status TEXT NOT NULL DEFAULT 'queued',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE (task_id, comment_id)
);`

// TestSchemaMigrationConvergesLegacyAndFresh 钉住「同表只有一份建表」之后的收敛性：
// 新建库与由旧窄 DDL 升级的库，迁移后必须给出相同的列集、默认值与索引。
//
// 之前 task_activities / continue_requests 各有两个 CREATE，先执行者决定 schema，
// 再靠 ALTER 补齐另一份的列；只要执行顺序被重排就会得到不同的库。这个测试让
// 顺序无关性变成可验证的性质，而不是注释里的承诺。
func TestSchemaMigrationConvergesLegacyAndFresh(t *testing.T) {
	realMigrate(t)
	fresh := openSchemaTestDB(t, filepath.Join(t.TempDir(), "fresh.db"))
	legacy := openSchemaTestDB(t, filepath.Join(t.TempDir(), "legacy.db"))
	// 模拟线上库存量：A1 的窄 task_activities 与窄 continue_requests。
	for _, stmt := range []string{legacyTaskActivitiesDDL, legacyContinueRequestsDDL} {
		if _, err := legacy.Exec(stmt); err != nil {
			t.Fatalf("seed legacy ddl: %v", err)
		}
	}

	databases := map[string]*sql.DB{"fresh": fresh, "legacy": legacy}
	for name, db := range databases {
		if err := MigrateTaskSchema(db); err != nil {
			t.Fatalf("%s: migrate: %v", name, err)
		}
		// 迁移是幂等的：第二次启动不应失败、不应重复登记账本。
		if err := MigrateTaskSchema(db); err != nil {
			t.Fatalf("%s: second migrate: %v", name, err)
		}
	}

	tables := []string{
		"tasks", "task_activities", "continue_requests", "node_runs", "outbox_items",
		"router_sessions", "router_decisions", "router_task_state", "router_launch_effects",
		"router_events", "workflow_runs", "workflow_node_runs", "workflow_run_events",
		"task_worktrees", "task_execution_engines",
	}
	for _, table := range tables {
		freshCols := schemaColumns(t, fresh, table)
		legacyCols := schemaColumns(t, legacy, table)
		if !reflect.DeepEqual(freshCols, legacyCols) {
			t.Errorf("%s columns diverge:\nfresh:  %v\nlegacy: %v", table, freshCols, legacyCols)
		}
		freshIdx := schemaIndexes(t, fresh, table)
		legacyIdx := schemaIndexes(t, legacy, table)
		if !reflect.DeepEqual(freshIdx, legacyIdx) {
			t.Errorf("%s indexes diverge:\nfresh:  %v\nlegacy: %v", table, freshIdx, legacyIdx)
		}
	}

	for name, db := range databases {
		got, err := appliedSchemaMigrations(db)
		if err != nil {
			t.Fatalf("%s: read ledger: %v", name, err)
		}
		if !reflect.DeepEqual(got, schemaStepIDs) {
			t.Fatalf("%s: ledger = %v, want %v", name, got, schemaStepIDs)
		}
	}
}

// TestCanonicalTablesKeepEveryHistoricColumn 防止「统一建表」时静默丢列：
// 旧窄 DDL 补出来的每一列都必须仍在 canonical 表里。
func TestCanonicalTablesKeepEveryHistoricColumn(t *testing.T) {
	realMigrate(t)
	db := openSchemaTestDB(t, filepath.Join(t.TempDir(), "schema.db"))
	for _, stmt := range []string{legacyTaskActivitiesDDL, legacyContinueRequestsDDL} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed legacy ddl: %v", err)
		}
	}
	if err := MigrateTaskSchema(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	want := map[string][]string{
		"task_activities": {
			"id", "task_id", "type", "author", "role", "body", "workflow_choice",
			"workflow_version_id", "root_id", "status", "summary", "severity",
			"session_key", "payload_json", "tool_use_id", "run_id", "node_run_id",
			"reply_to_id", "router_decision_id", "purpose", "ordinal", "hidden",
			"created_at", "updated_at", "last_output_at",
		},
		"continue_requests": {
			"request_id", "task_id", "comment_id", "root_id", "node_run_id",
			"session_key", "message", "author", "workflow_choice", "status",
			"prev_attempt_id", "created_at", "updated_at",
		},
	}
	for table, cols := range want {
		got := schemaColumns(t, db, table)
		for _, col := range cols {
			if _, ok := got[col]; !ok {
				t.Errorf("%s lost column %q", table, col)
			}
		}
	}
}

func openSchemaTestDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

// schemaColumns 用列名映射 类型|NOT NULL|默认值|主键序，顺序无关。
func schemaColumns(t *testing.T, db *sql.DB, table string) map[string]string {
	t.Helper()
	rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		t.Fatalf("table_info(%s): %v", table, err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var (
			cid, notNull, pk int
			name, typ        string
			dflt             any
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			t.Fatalf("scan table_info(%s): %v", table, err)
		}
		out[name] = fmt.Sprintf("%s|%d|%v|%d", typ, notNull, dflt, pk)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("table_info(%s): %v", table, err)
	}
	if len(out) == 0 {
		t.Fatalf("%s has no columns (table missing?)", table)
	}
	return out
}

// schemaIndexes 用索引名映射 唯一性|列顺序，包含 SQLite 为 UNIQUE 约束自动建的下标。
func schemaIndexes(t *testing.T, db *sql.DB, table string) map[string]string {
	t.Helper()
	rows, err := db.Query(fmt.Sprintf(`PRAGMA index_list(%s)`, table))
	if err != nil {
		t.Fatalf("index_list(%s): %v", table, err)
	}
	defer rows.Close()
	type indexRow struct {
		name   string
		unique int
	}
	var indexes []indexRow
	for rows.Next() {
		var (
			seq     int
			name    string
			unique  int
			origin  string
			partial int
		)
		if err := rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			t.Fatalf("scan index_list(%s): %v", table, err)
		}
		indexes = append(indexes, indexRow{name: name, unique: unique})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("index_list(%s): %v", table, err)
	}
	out := map[string]string{}
	for _, idx := range indexes {
		cols, err := indexColumnNames(t, db, idx.name)
		if err != nil {
			t.Fatalf("index_info(%s): %v", idx.name, err)
		}
		out[idx.name] = fmt.Sprintf("unique=%d cols=%v", idx.unique, cols)
	}
	return out
}

func indexColumnNames(t *testing.T, db *sql.DB, index string) ([]string, error) {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM pragma_index_info(?) ORDER BY seqno`, index)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}
