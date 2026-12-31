package mindfs

import (
	"context"
	"database/sql"
	"testing"
)

func TestStopScopeLegacyStatusNormalizationDoesNotEnableDispatch(t *testing.T) {
	ctx := context.Background()
	store, svc, task, _, node, _, _ := lcStopScopeSetup(t, "legacy-normalization")
	if _, err := store.db.ExecContext(ctx, `UPDATE runflow_nodes SET status='queued' WHERE id=?`, node.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.sealAndRevokeTerminal(ctx, store, task, StatusSuccess, "stop"); err != nil {
		t.Fatal(err)
	}
	if err := store.migrateTaskNodeStates(); err != nil {
		t.Fatal(err)
	}
	got, err := store.RunflowNodeByID(ctx, node.ID)
	if err != nil || got.Status != RunflowNodePending {
		t.Fatalf("normalized=%+v err=%v", got, err)
	}
	if _, err = store.db.ExecContext(ctx, `UPDATE runflow_nodes SET status='running' WHERE id=?`, node.ID); err == nil {
		t.Fatal("sealed historical node restarted")
	}
	if _, err = store.db.ExecContext(ctx, `UPDATE runflow_nodes SET status='pending',execution_gen=execution_gen+1 WHERE id=?`, node.ID); err == nil {
		t.Fatal("sealed historical node requeued")
	}
}

func TestStopScopePendingUnknownProjectionPreservesSeal(t *testing.T) {
	ctx := context.Background()
	store, svc, task, _, _, _, _ := lcStopScopeSetup(t, "pending-diagnostic")
	if _, _, err := svc.sealAndRevokeTerminal(ctx, store, task, StatusSuccess, "stop"); err != nil {
		t.Fatal(err)
	}
	const note = "终态停止待核实：旧执行或停止决定尚未收口"
	if _, err := store.db.ExecContext(ctx, `UPDATE tasks SET status='pending',last_error=? WHERE id=?`, note, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE tasks SET status='pending',last_error=? WHERE id=?`, note, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE tasks SET status='running' WHERE id=?`, task.ID); err == nil {
		t.Fatal("pending diagnostic reauthorized sealed task")
	}
}

func TestStopScopeSchemaCompletesAfterLegacyTableUpgrade(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`CREATE TABLE tasks(id TEXT PRIMARY KEY,root_id TEXT NOT NULL,status TEXT NOT NULL,last_error TEXT NOT NULL DEFAULT ''); CREATE TABLE workflow_node_runs(id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if err = MigrateStopScopeSchema(db); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name='trg_stop_scope_block_node_requeue'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("legacy guard count=%d err=%v", n, err)
	}
	if _, err = db.Exec(`CREATE TABLE runflows(id TEXT PRIMARY KEY,task_id TEXT NOT NULL); CREATE TABLE runflow_nodes(id TEXT PRIMARY KEY,run_id TEXT NOT NULL,status TEXT NOT NULL,pending_reason TEXT NOT NULL DEFAULT '',execution_gen INTEGER NOT NULL DEFAULT 0,session_key TEXT NOT NULL DEFAULT ''); INSERT INTO tasks VALUES('task','root','pending',''); INSERT INTO runflows VALUES('run','task'); INSERT INTO runflow_nodes VALUES('node','run','cancelled','',0,''); INSERT INTO stop_scopes(scope_id,root_id,task_id,kind,state,terminal,terminal_status,created_at,updated_at) VALUES('terminal:task','root','task','terminal','sealed',1,'success','now','now')`); err != nil {
		t.Fatal(err)
	}
	if err = MigrateStopScopeSchema(db); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE runflow_nodes SET status='pending' WHERE id='node'`); err == nil {
		t.Fatal("modern node requeued after legacy upgrade")
	}
}

func TestStopScopeLegacyTaskNormalizationPreservesSeal(t *testing.T) {
	for _, old := range []string{"paused", "waiting_user", "queued"} {
		t.Run(old, func(t *testing.T) {
			ctx := context.Background()
			store, svc, task, _, _, _, _ := lcStopScopeSetup(t, "legacy-task-"+old)
			if _, _, err := svc.sealAndRevokeTerminal(ctx, store, task, StatusSuccess, "stop"); err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.ExecContext(ctx, `UPDATE tasks SET status=? WHERE id=?`, old, task.ID); err != nil {
				t.Fatal(err)
			}
			if err := store.migrateTaskNodeStates(); err != nil {
				t.Fatal(err)
			}
			got, err := store.GetTask(ctx, task.ID)
			if err != nil || got.Status != StatusPending {
				t.Fatalf("task=%+v err=%v", got, err)
			}
			if _, err := store.db.ExecContext(ctx, `UPDATE tasks SET status='running' WHERE id=?`, task.ID); err == nil {
				t.Fatal("legacy normalization allowed restart")
			}
		})
	}
}

func TestStopScopeUpgradeOldGuardBeforeLegacyNormalization(t *testing.T) {
	ctx := context.Background()
	store, svc, task, _, node, _, _ := lcStopScopeSetup(t, "old-guard-upgrade")
	if _, err := store.db.ExecContext(ctx, `UPDATE runflow_nodes SET status='queued' WHERE id=?`, node.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.sealAndRevokeTerminal(ctx, store, task, StatusSuccess, "stop"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`DROP TRIGGER trg_stop_scope_block_node_requeue; CREATE TRIGGER trg_stop_scope_block_node_requeue BEFORE UPDATE OF status ON runflow_nodes WHEN NEW.status='pending' BEGIN SELECT RAISE(ABORT,'old strict guard'); END; DELETE FROM stop_scope_schema_versions; INSERT INTO stop_scope_schema_versions(version) VALUES(3)`); err != nil {
		t.Fatal(err)
	}
	if err := store.migrateSchema(); err != nil {
		t.Fatal(err)
	}
	got, err := store.RunflowNodeByID(ctx, node.ID)
	if err != nil || got.Status != RunflowNodePending {
		t.Fatalf("normalized=%+v err=%v", got, err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE runflow_nodes SET status='running' WHERE id=?`, node.ID); err == nil {
		t.Fatal("old guard upgrade allowed restart")
	}
}

func TestStopScopeRecoversInterruptedOldSchemaUpgrade(t *testing.T) {
	store, _, _, _, _, _, _ := lcStopScopeSetup(t, "old-broken-trigger")
	root := store.root
	if _, err := store.db.Exec(`DROP TRIGGER trg_stop_scope_block_node_requeue; ALTER TABLE runflow_nodes DROP COLUMN pending_reason; CREATE TRIGGER trg_stop_scope_block_node_requeue BEFORE UPDATE OF status ON runflow_nodes WHEN NEW.pending_reason='recovery_required' BEGIN SELECT 1; END; DELETE FROM stop_scope_schema_versions; INSERT INTO stop_scope_schema_versions(version) VALUES(3)`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("reopen interrupted upgrade: %v", err)
	}
	defer upgraded.Close()
	var count int
	if err := upgraded.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name='trg_stop_scope_block_node_requeue'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("node guard count=%d err=%v", count, err)
	}
}
