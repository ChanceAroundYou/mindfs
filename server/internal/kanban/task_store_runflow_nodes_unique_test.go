package kanban

// runflow_nodes 唯一 Node 模型的破坏性升级测试（Scope: G-WTQ）：
// - 旧库（attempt 维度、每键多行）经迁移折叠为每 (run,node,loop,iteration) 一行，
//   保留最大 attempt 的行；同 attempt 平局按 updated_at DESC、id DESC 取胜者。
// - execution_gen 只搬不造（旧库没有这一列，折叠后保持 0）。
// - 有损时写 .pre-unique-node 备份；无损时不写。
// - 新库直建与旧库迁移后的 runflow_nodes 列集合收敛（TestRunflowNodesUniqueSchemaConvergence）。

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"mindfs/server/internal/fs"

	_ "modernc.org/sqlite"
)

// seedLegacyRunflowNodesDB 建一个旧形状库：runflow_nodes 带 attempt/prev_attempt_id/harness，
// 唯一键含 attempt 维。返回 dbPath 供备份路径核对。
func seedLegacyRunflowNodesDB(t *testing.T, root fs.RootInfo, withHarness bool) string {
	t.Helper()
	dbPath, err := taskDBPath(root)
	if err != nil {
		t.Fatalf("taskDBPath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatalf("mkdir db dir: %v", err)
	}
	harnessCol := ""
	if withHarness {
		harnessCol = " harness TEXT NOT NULL DEFAULT '',"
	}
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open old db: %v", err)
	}
	defer raw.Close()
	ddl := `
CREATE TABLE runflows (
 id TEXT PRIMARY KEY, task_id TEXT NOT NULL, version TEXT NOT NULL DEFAULT '',
 revision INTEGER NOT NULL DEFAULT 1, graph_json TEXT NOT NULL,
 node_states_json TEXT NOT NULL DEFAULT '{}', node_outputs_json TEXT NOT NULL DEFAULT '{}',
 selected_routes_json TEXT NOT NULL DEFAULT '{}', loop_state_json TEXT NOT NULL DEFAULT '{}',
 loop_exit_expr_json TEXT NOT NULL DEFAULT '{}', created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE TABLE runflow_nodes (
 id TEXT PRIMARY KEY, run_id TEXT NOT NULL, node_id TEXT NOT NULL, loop_path TEXT NOT NULL DEFAULT '',
 iteration INTEGER NOT NULL DEFAULT 0, attempt INTEGER NOT NULL DEFAULT 1,` + harnessCol + `
 agent TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '',
 session_key TEXT NOT NULL DEFAULT '', status TEXT NOT NULL, input_json TEXT NOT NULL DEFAULT '{}',
 output_json TEXT NOT NULL DEFAULT '{}', started_at TEXT NOT NULL DEFAULT '', finished_at TEXT NOT NULL DEFAULT '',
 prev_attempt_id TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 UNIQUE(run_id,node_id,loop_path,iteration,attempt)
);
CREATE INDEX idx_runflow_nodes_run ON runflow_nodes(run_id,created_at);`
	if _, err := raw.Exec(ddl); err != nil {
		t.Fatalf("seed old schema: %v", err)
	}
	return dbPath
}

func legacyInsert(t *testing.T, raw *sql.DB, id, runID, nodeID string, attempt int, session, status, prevAttemptID, createdAt, updatedAt string) {
	t.Helper()
	if _, err := raw.Exec(
		`INSERT INTO runflow_nodes(id,run_id,node_id,loop_path,iteration,attempt,session_key,status,prev_attempt_id,created_at,updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		id, runID, nodeID, "", 0, attempt, session, status, prevAttemptID, createdAt, updatedAt,
	); err != nil {
		t.Fatalf("seed legacy row %s: %v", id, err)
	}
}

// 有损折叠：同键多 attempt 只留最大 attempt 的行（旧库 5 键 UNIQUE 保证同 attempt
// 不会有两行，故折叠判据就是 attempt 最大者，平局分支在旧形状下不可达）。
func TestRebuildRunflowNodesUniqueCollapsesLegacyAttempts(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("unique-collapse-root", "unique-collapse-root", t.TempDir())
	dbPath := seedLegacyRunflowNodesDB(t, root, true)
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open old db: %v", err)
	}
	// build：attempt 1(fail) vs attempt 2(success) → 留 attempt 2 的会话与终态。
	legacyInsert(t, raw, "nr-a1", "run-1", "build", 1, "sess-a1", RunflowNodeFail, "", "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z")
	legacyInsert(t, raw, "nr-a2", "run-1", "build", 2, "sess-a2", RunflowNodeSuccess, "nr-a1", "2026-12-01T02:00:00Z", "2026-12-02T00:00:00Z")
	// gate：单 attempt 行原样保留。
	legacyInsert(t, raw, "nr-b1", "run-1", "gate", 1, "sess-b1", RunflowNodeSuccess, "", "2026-12-01T00:00:00Z", "2026-12-01T03:00:00Z")
	// 另一 run 的 attempt 3 行。
	legacyInsert(t, raw, "nr-d3", "run-2", "x", 3, "sess-d", RunflowNodeCancelled, "", "2026-12-01T00:00:00Z", "2026-12-01T06:00:00Z")
	if err := raw.Close(); err != nil {
		t.Fatalf("close old db: %v", err)
	}

	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore after legacy schema: %v", err)
	}
	defer store.Close()

	rows, err := store.ListRunflowNodes(ctx, "run-1")
	if err != nil {
		t.Fatalf("ListRunflowNodes: %v", err)
	}
	byNode := map[string]RunflowNode{}
	for _, row := range rows {
		byNode[row.NodeID] = row
	}
	if len(rows) != 2 || len(byNode) != 2 {
		t.Fatalf("want 2 collapsed rows, got %d: %#v", len(rows), rows)
	}
	if got := byNode["build"]; got.ID != "nr-a2" || got.SessionKey != "sess-a2" || got.Status != RunflowNodeSuccess {
		t.Fatalf("build survivor = %#v, want nr-a2/sess-a2/success", got)
	}
	if got := byNode["gate"]; got.ID != "nr-b1" || got.SessionKey != "sess-b1" {
		t.Fatalf("gate survivor = %#v, want nr-b1/sess-b1", got)
	}
	// execution_gen 只搬不造：旧库没有这一列，折叠后保持 0。
	for _, row := range rows {
		if row.ExecutionGen != 0 {
			t.Fatalf("row %s ExecutionGen=%d, want 0 (copied, not fabricated)", row.ID, row.ExecutionGen)
		}
	}

	// attempt/prev_attempt_id 列已删，旧列写不进去。
	if _, err := store.db.Exec(
		`INSERT INTO runflow_nodes(id,run_id,node_id,attempt,status,created_at,updated_at)
		 VALUES('x','run-1','build',1,'queued','2026-12-03T00:00:00Z','2026-12-03T00:00:00Z')`); err == nil {
		t.Fatal("attempt column must be gone after rebuild")
	}
	// 4 键唯一被强制：同键再插一行必须失败。
	if _, err := store.db.Exec(
		`INSERT INTO runflow_nodes(id,run_id,node_id,status,created_at,updated_at)
		 VALUES('x2','run-1','build','queued','2026-12-03T00:00:00Z','2026-12-03T00:00:00Z')`); err == nil {
		t.Fatal("duplicate (run,node,loop,iteration) must violate UNIQUE")
	}
	// 索引保留。
	var idxCount int
	if err := store.db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_runflow_nodes_run'`).Scan(&idxCount); err != nil {
		t.Fatalf("count index: %v", err)
	}
	if idxCount != 1 {
		t.Fatal("idx_runflow_nodes_run must survive the rebuild")
	}
	// 有损 → 备份存在。
	if _, err := os.Stat(dbPath + ".pre-unique-node"); err != nil {
		t.Fatalf("lossy collapse must keep a backup: %v", err)
	}
}

// 无损库（每键一行、attempt 全 1、无 prev_attempt_id、无多余列）不写备份。
func TestRebuildRunflowNodesUniqueNoBackupWhenClean(t *testing.T) {
	root := fs.NewRootInfo("unique-clean-root", "unique-clean-root", t.TempDir())
	dbPath := seedLegacyRunflowNodesDB(t, root, false)
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open old db: %v", err)
	}
	legacyInsert(t, raw, "nr-1", "run-1", "build", 1, "sess-1", RunflowNodeQueued, "", "2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z")
	legacyInsert(t, raw, "nr-2", "run-1", "verify", 1, "sess-2", RunflowNodeSuccess, "", "2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z")
	if err := raw.Close(); err != nil {
		t.Fatalf("close old db: %v", err)
	}
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	defer store.Close()
	if _, err := os.Stat(dbPath + ".pre-unique-node"); err == nil {
		t.Fatal("clean DB must not produce a backup")
	} else if !os.IsNotExist(err) {
		t.Fatalf("stat backup: %v", err)
	}
	got, err := store.RunflowNodeByKey(context.Background(), "run-1", "build", "", 0)
	if err != nil || got.ID != "nr-1" || got.Status != RunflowNodeQueued {
		t.Fatalf("clean row after rebuild = %#v err=%v", got, err)
	}
}

// 新库直建与旧库迁移后的 runflow_nodes 列集合必须收敛（迁移文件的文档注释钉这个名字）。
func TestRunflowNodesUniqueSchemaConvergence(t *testing.T) {
	freshRoot := fs.NewRootInfo("unique-fresh-root", "unique-fresh-root", t.TempDir())
	fresh, err := NewTaskStore(freshRoot)
	if err != nil {
		t.Fatalf("NewTaskStore fresh: %v", err)
	}
	defer fresh.Close()

	legacyRoot := fs.NewRootInfo("unique-legacy-root", "unique-legacy-root", t.TempDir())
	dbPath := seedLegacyRunflowNodesDB(t, legacyRoot, true)
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open old db: %v", err)
	}
	legacyInsert(t, raw, "nr-1", "run-1", "build", 1, "sess-1", RunflowNodeQueued, "", "2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z")
	if err := raw.Close(); err != nil {
		t.Fatalf("close old db: %v", err)
	}
	migrated, err := NewTaskStore(legacyRoot)
	if err != nil {
		t.Fatalf("NewTaskStore migrated: %v", err)
	}
	defer migrated.Close()

	freshCols, err := runflowNodeColumnNames(fresh.db)
	if err != nil {
		t.Fatalf("fresh columns: %v", err)
	}
	migratedCols, err := runflowNodeColumnNames(migrated.db)
	if err != nil {
		t.Fatalf("migrated columns: %v", err)
	}
	if len(freshCols) != len(migratedCols) {
		t.Fatalf("column count fresh=%d migrated=%d", len(freshCols), len(migratedCols))
	}
	for i := range freshCols {
		if freshCols[i] != migratedCols[i] {
			t.Fatalf("column %d: fresh=%q migrated=%q", i, freshCols[i], migratedCols[i])
		}
	}
	for _, col := range freshCols {
		if col == "attempt" || col == "prev_attempt_id" || col == "harness" {
			t.Fatalf("vestigial column %q must not exist in converged schema", col)
		}
	}
	// 两个库都强制 4 键唯一：新库同键插两行第二行必须失败；
	// 迁移库的 legacy 行 nr-1 已占 (run-1, build)，同键再插必须失败。
	if _, err := fresh.db.Exec(
		`INSERT INTO runflow_nodes(id,run_id,node_id,status,created_at,updated_at)
		 VALUES('fresh-1','run-1','build','queued','2026-12-03T00:00:00Z','2026-12-03T00:00:00Z')`); err != nil {
		t.Fatalf("fresh: first insert: %v", err)
	}
	if _, err := fresh.db.Exec(
		`INSERT INTO runflow_nodes(id,run_id,node_id,status,created_at,updated_at)
		 VALUES('fresh-2','run-1','build','queued','2026-12-03T00:00:00Z','2026-12-03T00:00:00Z')`); err == nil {
		t.Fatal("fresh: duplicate key must violate UNIQUE")
	}
	if _, err := migrated.db.Exec(
		`INSERT INTO runflow_nodes(id,run_id,node_id,status,created_at,updated_at)
		 VALUES('mig-1','run-1','build','queued','2026-12-03T00:00:00Z','2026-12-03T00:00:00Z')`); err == nil {
		t.Fatal("migrated: duplicate key must violate UNIQUE")
	}
}

func runflowNodeColumnNames(db *sql.DB) ([]string, error) {
	rows, err := db.Query(`PRAGMA table_info(runflow_nodes)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var cid int
		var name, ctype string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}