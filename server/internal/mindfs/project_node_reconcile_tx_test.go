package mindfs

import (
	"context"
	"errors"
	"testing"
)

func TestProjectNodeReconcileReceiptAndSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name, mutation string
		receipt        bool
		conflict       bool
		skipped        bool
	}{
		{name: "already aligned", receipt: true},
		{name: "superseded", mutation: "cancelled", skipped: true},
		{name: "run revision changed", mutation: "revision", conflict: true},
		{name: "run binding changed", mutation: "run", conflict: true},
		{name: "node generation changed", mutation: "generation", conflict: true},
		{name: "node changes when writer lock acquired", mutation: "lock", conflict: true},
		{name: "node pending reason changed", mutation: "pending", conflict: true},
		{name: "node worktree changed", mutation: "worktree", conflict: true},
		{name: "node iteration changed", mutation: "iteration", conflict: true},
		{name: "node output changed", mutation: "output", conflict: true},
		{name: "receipt failure", mutation: "failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			svc, root, store, task, run := newRuntimeHarness(t, agentGraph("build"), "reconcile-receipt-run")
			status := RunflowNodeSuccess
			if tc.mutation == "cancelled" {
				status = RunflowNodeCancelled
			}
			upsertBriefAttempt(t, store, run.ID, "build", 1, status, "session")
			run, err := store.RunflowByID(ctx, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			row, err := store.RunflowNodeByKey(ctx, run.ID, "build", "", 0)
			if err != nil {
				t.Fatal(err)
			}
			effect := projectEffect{action: "reconcile-effect", task: task.ID, run: run.ID, kind: "control_node", digest: "digest"}
			ctx = context.WithValue(ctx, projectEffectKey{}, effect)
			var query string
			switch tc.mutation {
			case "revision":
				query = `UPDATE runflows SET revision=revision+1 WHERE id='reconcile-receipt-run'`
			case "run":
				query = `UPDATE task_execution_engines SET runflow_id='other-run' WHERE task_id=?`
			case "generation":
				query = `UPDATE runflow_nodes SET execution_gen=execution_gen+1 WHERE id=?`
			case "lock":
				query = `CREATE TRIGGER mutate_on_lock AFTER UPDATE OF revision ON runflows BEGIN UPDATE runflow_nodes SET execution_gen=execution_gen+1 WHERE run_id=NEW.id; END`
			case "pending":
				query = `UPDATE runflow_nodes SET pending_reason='changed' WHERE id=?`
			case "worktree":
				query = `UPDATE runflow_nodes SET worktree_id='changed' WHERE id=?`
			case "iteration":
				query = `UPDATE runflow_nodes SET iteration=iteration+1 WHERE id=?`
			case "output":
				query = `UPDATE runflow_nodes SET output_json='{"unverified":true}' WHERE id=?`
			case "failure":
				query = `CREATE TRIGGER fail_reconcile_receipt BEFORE INSERT ON task_events WHEN NEW.type='project_effect' BEGIN SELECT RAISE(ABORT,'injected receipt failure'); END`
			}
			if query != "" {
				var args []any
				switch tc.mutation {
				case "run":
					args = []any{task.ID}
				case "generation", "pending", "worktree", "iteration", "output":
					args = []any{row.ID}
				}
				if _, err := store.db.ExecContext(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			out, err := svc.reconcileNodeProjection(ctx, root.ID, task.ID, "build", "inspect", &row, run)
			if tc.conflict && !errors.Is(err, ErrProjectActionSubmitConflict) {
				t.Fatalf("expected conflict, got %v", err)
			}
			if tc.mutation == "failure" && err == nil {
				t.Fatal("expected receipt error")
			}
			if !tc.conflict && tc.mutation != "failure" && err != nil {
				t.Fatal(err)
			}
			if tc.skipped != (len(out.Skipped) > 0) {
				t.Fatalf("result=%+v", out)
			}
			var count int
			if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM task_events WHERE id=?`, effect.event().ID).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if (count == 1) != tc.receipt {
				t.Fatalf("receipt count=%d", count)
			}
			if tc.mutation == "failure" {
				after, e := store.RunflowByID(ctx, run.ID)
				if e != nil || after.Revision != run.Revision {
					t.Fatalf("failure changed run %+v err=%v", after, e)
				}
			}
		})
	}
}
