package kanban

import (
	"context"
	"testing"
)

func TestTerminalSealBlocksInterruptedCompletionRequeue(t *testing.T) {
	ctx := context.Background()
	store, svc, task, run, node, _, _ := lcStopScopeSetup(t, "interrupted-completion")
	if _, _, err := svc.sealAndRevokeTerminal(ctx, store, task, StatusSuccess, "operator completion"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE runflow_nodes SET status='cancelled' WHERE id=?`, node.ID); err != nil {
		t.Fatal(err)
	}
	// A legacy database retains the old trigger definitions across restart.
	if _, err := store.db.ExecContext(ctx, `DROP TRIGGER trg_stop_scope_block_node_requeue`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `CREATE TRIGGER trg_stop_scope_block_node_requeue BEFORE UPDATE OF status ON runflow_nodes BEGIN SELECT 1; END`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `DELETE FROM stop_scope_schema_versions WHERE version=1`); err != nil {
		t.Fatal(err)
	}
	stopScopeMigrateMu.Lock()
	delete(stopScopeSchemaDBs, store.db)
	stopScopeMigrateMu.Unlock()
	if err := MigrateStopScopeSchema(store.db); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE runflow_nodes SET status='pending' WHERE id=?`, node.ID); err == nil {
		t.Fatal("sealed terminal allowed cancelled node to requeue")
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE tasks SET status='running' WHERE id=?`, task.ID); err == nil {
		t.Fatal("sealed terminal allowed task running")
	}
	got, err := store.RunflowNodeByID(ctx, node.ID)
	if err != nil || got.Status != RunflowNodeCancelled {
		t.Fatalf("node = %+v, err=%v", got, err)
	}
	_ = run
}

func TestTerminalSealOnlyExplicitReopenReauthorizes(t *testing.T) {
	ctx := context.Background()
	store, svc, task, _, _, _, _ := lcStopScopeSetup(t, "late-update")
	if _, err := svc.Complete(ctx, MoveInput{RootID: task.RootID, TaskID: task.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE tasks SET status='pending' WHERE id=?`, task.ID); err == nil {
		t.Fatal("late update reopened terminal task")
	}
	if _, err := svc.Reopen(ctx, MoveInput{RootID: task.RootID, TaskID: task.ID}); err != nil {
		t.Fatal(err)
	}
	scope, err := loadStopScope(ctx, store.db, "terminal:"+task.ID)
	if err != nil || scope.State != StopScopeStateReauthorized {
		t.Fatalf("scope = %+v err=%v", scope, err)
	}
}
