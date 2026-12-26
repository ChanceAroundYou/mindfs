package kanban

import (
	"context"
	"database/sql"
	"testing"

	"mindfs/server/internal/fs"
)

func TestLegacyRunflowStartup(t *testing.T) {
	root := fs.NewRootInfo("upgrade", "upgrade", t.TempDir())
	path := seedLegacyRunflowNodesDB(t, root, false)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	legacyInsert(t, db, "n", "r", "build", 1, "bound", RunflowNodeSuccess, "", "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z")
	_, err = db.Exec(schemaRunflowEventsDDL + `
 INSERT INTO runflows(id,task_id,graph_json,created_at,updated_at) VALUES('r','t','{}','2026-12-01T00:00:00Z','2026-12-01T01:00:00Z');
 INSERT INTO runflow_events(run_id,seq,type,created_at) VALUES('r',1,'started','2026-12-01T00:00:00Z');
 ALTER TABLE runflows RENAME TO workflow_runs;
 ALTER TABLE runflow_nodes RENAME TO workflow_node_runs;
 ALTER TABLE runflow_events RENAME TO workflow_run_events;
 CREATE TABLE task_execution_engines(task_id TEXT PRIMARY KEY,engine TEXT NOT NULL DEFAULT 'legacy',workflow_run_id TEXT NOT NULL DEFAULT '',updated_at TEXT NOT NULL);
 INSERT INTO task_execution_engines VALUES('t','workflow','r','2026-12-01T00:00:00Z');`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	for i := 0; i < 2; i++ {
		s, err := NewTaskStore(root)
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		e, err := s.TaskEngine(ctx, "t")
		if err != nil || e.RunflowID != "r" {
			t.Fatalf("engine=%+v err=%v", e, err)
		}
		events, err := s.ListRunflowEvents(ctx, "r")
		if err != nil || len(events) != 1 {
			t.Fatalf("events=%v err=%v", events, err)
		}
		var session string
		if err := s.db.QueryRow(`SELECT runflow_nodes.session_key FROM runflow_nodes JOIN runflows ON runflows.id=runflow_nodes.run_id WHERE runflow_nodes.id='n'`).Scan(&session); err != nil || session != "bound" {
			t.Fatalf("session=%q err=%v", session, err)
		}
		s.Close()
	}
}

func TestDuplicateRunflowStartup(t *testing.T) {
	for _, tc := range []struct{ name, extra string }{
		{"empty", ""},
		{"legacyHistory", "INSERT INTO workflow_run_events VALUES (1)"},
		{"currentHistory", "INSERT INTO runflows VALUES (1)"},
		{"both", "INSERT INTO workflow_runs VALUES (1); INSERT INTO runflows VALUES (2)"},
		{"dependent", "CREATE TABLE other(id REFERENCES workflow_node_runs(id))"},
		{"partial", "DROP TABLE runflow_events"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			_, err = db.Exec(`CREATE TABLE workflow_runs(id INTEGER PRIMARY KEY);
 CREATE TABLE workflow_node_runs(id INTEGER PRIMARY KEY);
 CREATE TABLE workflow_run_events(id INTEGER PRIMARY KEY);
 CREATE TABLE runflows(id INTEGER PRIMARY KEY);
 CREATE TABLE runflow_nodes(id INTEGER PRIMARY KEY);
 CREATE TABLE runflow_events(id INTEGER PRIMARY KEY);` + tc.extra)
			if err != nil {
				t.Fatal(err)
			}
			s := &TaskStore{db: db}
			for i := 0; i < 2; i++ {
				err = s.upgradeRunflowNames()
				if tc.extra != "" {
					if err == nil || !s.hasTable("workflow_runs") || !s.hasTable("workflow_node_runs") || !s.hasTable("workflow_run_events") {
						t.Fatalf("unsafe migration: %v", err)
					}
				} else if err != nil || s.hasLegacyRunflowSchema() || s.hasTable("workflow_run_events") || !s.hasTable("runflows") || !s.hasTable("runflow_nodes") || !s.hasTable("runflow_events") {
					t.Fatalf("empty duplicate migration: %v", err)
				}
			}
		})
	}
}

// 重现 Windows 新版 → 旧安装包重建旧表 → 新版再次打开同一设备库。
func TestRecreatedLegacyRunflowTables(t *testing.T) {
	root := fs.NewRootInfo("edge", "edge", t.TempDir())
	s, err := NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	const old = `CREATE TABLE workflow_runs(id TEXT PRIMARY KEY);
CREATE TABLE workflow_node_runs(id TEXT PRIMARY KEY, harness TEXT, run_id TEXT REFERENCES workflow_runs(id));
CREATE TABLE workflow_run_events(id TEXT PRIMARY KEY);
CREATE INDEX IF NOT EXISTS idx_workflow_node_runs_run ON workflow_node_runs(run_id);`
	for cycle := 1; cycle <= 3; cycle++ {
		if _, err := s.db.Exec(old); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s, err = NewTaskStore(root)
		if err != nil {
			t.Fatalf("cycle %d: %v", cycle, err)
		}
		if s.hasLegacyRunflowSchema() || s.hasTable("workflow_run_events") {
			t.Fatal("legacy names active")
		}
		var n int
		if err := s.db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE type='table' AND name GLOB 'retired_empty_*'").Scan(&n); err != nil || n != 3*cycle {
			t.Fatalf("cycle %d: preserved=%d err=%v", cycle, n, err)
		}
	}
	defer s.Close()
	if err := s.upgradeRunflowNames(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(old + "CREATE VIEW pending_legacy AS SELECT * FROM workflow_runs;"); err != nil {
		t.Fatal(err)
	}
	if err := s.upgradeRunflowNames(); err == nil || !s.hasTable("workflow_runs") {
		t.Fatalf("external dependency did not roll back: %v", err)
	}
}
