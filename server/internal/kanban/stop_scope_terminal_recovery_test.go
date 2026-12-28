package kanban

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestTerminalScopeStartupReconcilesInterruptedCompletion(t *testing.T) {
	ctx := context.Background()
	store, svc, task, _, node, _, _ := lcStopScopeSetup(t, "recover-terminal")
	if _, _, err := svc.sealAndRevokeTerminal(ctx, store, task, StatusSuccess, "operator completed"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CancelRunflowNode(ctx, node, "stop scope: terminal:"+task.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := svc.RecoverOnStartupForRoot(ctx, task.RootID, nil); err != nil {
			t.Fatal(err)
		}
		got, err := store.GetTask(ctx, task.ID)
		if err != nil || got.Status != StatusSuccess {
			t.Fatalf("recovery %d task=%+v err=%v", i, got, err)
		}
		gotNode, err := store.RunflowNodeByID(ctx, node.ID)
		if err != nil || gotNode.Status != RunflowNodeCancelled {
			t.Fatalf("node=%+v err=%v", gotNode, err)
		}
	}
}

func TestTerminalScopeConcurrentReconciliation(t *testing.T) {
	ctx := context.Background()
	store, svc, task, _, node, _, _ := lcStopScopeSetup(t, "concurrent-recovery")
	if _, _, err := svc.sealAndRevokeTerminal(ctx, store, task, StatusCancelled, "operator cancelled"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CancelRunflowNode(ctx, node, "stop scope: terminal:"+task.ID); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := svc.RecoverOnStartupForRoot(ctx, task.RootID, nil); errs <- err }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	got, err := store.GetTask(ctx, task.ID)
	if err != nil || got.Status != StatusCancelled {
		t.Fatalf("task=%+v err=%v", got, err)
	}
	var count int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_events WHERE task_id=? AND type='terminal_scope_reconciled'`, task.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("events=%d err=%v", count, err)
	}
}

func TestTerminalScopeReconciliationKeepsUncertainEvidence(t *testing.T) {
	for _, tc := range []string{"live node", "bound worker", "conflicting terminal", "unconfirmed seal"} {
		t.Run(tc, func(t *testing.T) {
			ctx := context.Background()
			store, svc, task, _, node, _, _ := lcStopScopeSetup(t, "uncertain-"+tc)
			if _, _, err := svc.sealAndRevokeTerminal(ctx, store, task, StatusSuccess, "operator completed"); err != nil {
				t.Fatal(err)
			}
			if tc != "live node" {
				if _, err := store.CancelRunflowNode(ctx, node, "stop scope"); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "unconfirmed seal" {
				if _, err := store.db.ExecContext(ctx, `UPDATE stop_scopes SET state='sealed',result_json='{}' WHERE scope_id=?`, "terminal:"+task.ID); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "bound worker" {
				if err := svc.BindStopScopeWorker(ctx, task.RootID, task.ID, node.ID, "writer", "worker"); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "conflicting terminal" {
				scope, err := loadStopScope(ctx, store.db, "terminal:"+task.ID)
				if err != nil {
					t.Fatal(err)
				}
				scope.ScopeID = "other-terminal"
				scope.TerminalStatus = StatusCancelled
				if err := writeStopScope(ctx, store.db, scope); err != nil {
					t.Fatal(err)
				}
			}
			if err := svc.reconcileInterruptedTerminalScopes(ctx, store); err != nil {
				t.Fatal(err)
			}
			got, err := store.GetTask(ctx, task.ID)
			if err != nil || got.Status != StatusPending || got.LastError == "" {
				t.Fatalf("uncertain task=%+v err=%v", got, err)
			}
			if _, err := svc.Resume(ctx, MoveInput{RootID: task.RootID, TaskID: task.ID}); !errors.Is(err, ErrStopScopeSealed) {
				t.Fatalf("resume error=%v", err)
			}
			if _, err := svc.RunNow(ctx, MoveInput{RootID: task.RootID, TaskID: task.ID}); !errors.Is(err, ErrStopScopeSealed) {
				t.Fatalf("run now error=%v", err)
			}
			fresh, err := store.RunflowNodeByID(ctx, node.ID)
			if err != nil || fresh.ExecutionGen != node.ExecutionGen {
				t.Fatalf("node=%+v err=%v", fresh, err)
			}
		})
	}
}

func TestTerminalScopeRecoveryAfterStatusWriteFailure(t *testing.T) {
	ctx := context.Background()
	store, svc, task, _, node, _, _ := lcStopScopeSetup(t, "write-failure")
	if _, err := store.db.ExecContext(ctx, `CREATE TRIGGER fail_terminal_projection BEFORE UPDATE OF status ON tasks WHEN NEW.status='success' BEGIN SELECT RAISE(ABORT, 'injected projection failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Complete(ctx, MoveInput{RootID: task.RootID, TaskID: task.ID, Reason: "operator completed"}); err == nil {
		t.Fatal("expected injected status write failure")
	}
	if _, err := store.db.ExecContext(ctx, `DROP TRIGGER fail_terminal_projection`); err != nil {
		t.Fatal(err)
	}
	before, err := store.RunflowNodeByID(ctx, node.ID)
	if err != nil || before.Status != RunflowNodeCancelled {
		t.Fatalf("node after failure=%+v err=%v", before, err)
	}
	scope, err := loadStopScope(ctx, store.db, "terminal:"+task.ID)
	if err != nil || scope.State != StopScopeStateConfirmed {
		t.Fatalf("scope=%+v err=%v", scope, err)
	}
	root := store.root
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc = NewService(testRoots{root: root})
	svc.SetWriterGate(NewWriterGate())
	svc.stores = map[string]*TaskStore{root.ID: store}
	if _, err := svc.RecoverOnStartupForRoot(ctx, task.RootID, nil); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetTask(ctx, task.ID)
	if err != nil || got.Status != StatusSuccess {
		t.Fatalf("task=%+v err=%v", got, err)
	}
}

func TestTerminalScopeReconciliationRollsBackOnEventFailure(t *testing.T) {
	ctx := context.Background()
	store, svc, task, _, node, _, _ := lcStopScopeSetup(t, "recovery-event-failure")
	if _, _, err := svc.sealAndRevokeTerminal(ctx, store, task, StatusSuccess, "done"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CancelRunflowNode(ctx, node, "terminal stop"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `CREATE TRIGGER fail_reconcile_event BEFORE INSERT ON task_events WHEN NEW.type='terminal_scope_reconciled' BEGIN SELECT RAISE(ABORT, 'injected event failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := svc.reconcileInterruptedTerminalScopes(ctx, store); err == nil {
		t.Fatal("expected event write failure")
	}
	got, err := store.GetTask(ctx, task.ID)
	if err != nil || got.Status != StatusRunning {
		t.Fatalf("partial projection: %+v err=%v", got, err)
	}
	if _, err := store.db.ExecContext(ctx, `DROP TRIGGER fail_reconcile_event`); err != nil {
		t.Fatal(err)
	}
	if err := svc.reconcileInterruptedTerminalScopes(ctx, store); err != nil {
		t.Fatal(err)
	}
	got, err = store.GetTask(ctx, task.ID)
	if err != nil || got.Status != StatusSuccess {
		t.Fatalf("retry projection: %+v err=%v", got, err)
	}
}

func TestTerminalScopeLateConfirmationCannotResealReopenedTask(t *testing.T) {
	ctx := context.Background()
	store, svc, task, _, node, _, _ := lcStopScopeSetup(t, "late-confirm")
	_, res, err := svc.sealAndRevokeTerminal(ctx, store, task, StatusSuccess, "done")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CancelRunflowNode(ctx, node, "terminal stop"); err != nil {
		t.Fatal(err)
	}
	if err := svc.reconcileInterruptedTerminalScopes(ctx, store); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reopen(ctx, MoveInput{RootID: task.RootID, TaskID: task.ID}); err != nil {
		t.Fatal(err)
	}
	if err := svc.confirmStopScopeResult(ctx, store, res); err != nil {
		t.Fatal(err)
	}
	scope, err := loadStopScope(ctx, store.db, "terminal:"+task.ID)
	if err != nil || scope.State != StopScopeStateReauthorized {
		t.Fatalf("late confirmation changed scope: %+v err=%v", scope, err)
	}
}

func TestTerminalScopeRecoveryUsesCurrentRootOnly(t *testing.T) {
	ctx := t.Context()
	store, svc, task, _, node, _, _ := lcStopScopeSetup(t, "recover-other-root")
	if _, _, err := svc.sealAndRevokeTerminal(ctx, store, task, StatusSuccess, "operator completed"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CancelRunflowNode(ctx, node, "sealed"); err != nil {
		t.Fatal(err)
	}
	before, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	other := store.root
	other.ID = "neighbor"
	if err := svc.reconcileInterruptedTerminalScopes(ctx, &TaskStore{db: store.db, root: other}); err != nil {
		t.Fatal(err)
	}
	after, err := store.GetTask(ctx, task.ID)
	if err != nil || after.Status != before.Status || after.LastError != before.LastError {
		t.Fatalf("neighbor modified task: %v %v", after.Status, err)
	}
}
