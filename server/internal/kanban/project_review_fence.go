package kanban

import (
	"context"
	"database/sql"
	"fmt"
)

// The receipt table is the producer, independent of wake delivery. Capture
// before checking the proposal, compare inside the actual SQLite write.
type reviewFenceKey struct{}
type projectReviewFence struct {
	task, run, revision string
	active              bool
}

func readReviewFence(ctx context.Context, q queryRower, id, run string) (projectReviewFence, error) {
	f := projectReviewFence{task: id, run: run}
	present, err := projectExecTablePresent(ctx, q, "project_delivery_reviews")
	if err != nil || !present {
		return f, err
	}
	var receipts string
	err = q.QueryRowContext(ctx, `SELECT COALESCE(group_concat(entry,''),''),COALESCE(MAX(active),0) FROM (
 SELECT json_array(action_id,status,updated_at,error,findings_json) entry,status='running' active
 FROM project_delivery_reviews WHERE task_id=? AND run_id=? ORDER BY rowid)`, id, run).Scan(&receipts, &f.active)
	if receipts != "" {
		f.revision = projectPayloadHash(receipts)
	}
	return f, err
}

func bindReviewFence(ctx context.Context, s *TaskStore, p projectCloseoutProposal) (context.Context, error) {
	switch p.Kind {
	case "complete_task", "record_acceptance", "archive_task", "disposition":
	default:
		return ctx, nil
	}
	f, err := readReviewFence(ctx, s.db, p.Args.TaskID, p.Args.RunID)
	if err != nil {
		return ctx, err
	}
	if f.active && !(p.Kind == "disposition" && !p.Args.Disposition.terminal()) && !(p.Kind == "record_acceptance" && p.Args.OwnerDecision != nil && p.Args.OwnerDecision.Outcome != "complete") {
		return ctx, fmt.Errorf("%w: independent review in progress", ErrWorkflowTurnActive)
	}
	return context.WithValue(ctx, reviewFenceKey{}, f), nil
}

func checkReviewFence(ctx context.Context, tx *sql.Tx, id string) error {
	want, ok := ctx.Value(reviewFenceKey{}).(projectReviewFence)
	if !ok {
		return nil
	}
	got, err := readReviewFence(ctx, tx, id, want.run)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("%w: independent review changed, inspect current evidence", ErrProjectActionSubmitConflict)
	}
	return nil
}

// Seal and review launch contend on the same database. Once sealed no
// new review can start, even if another process had already read the task.
func writeGuardedScope(ctx context.Context, db *sql.DB, scope StopScope) error {
	if _, ok := ctx.Value(reviewFenceKey{}).(projectReviewFence); !ok || scope.State != StopScopeStateSealed || (!scope.Terminal && scope.Kind != string(StopScopeCancelTask)) {
		return persistStopScope(ctx, db, scope)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = checkReviewFence(ctx, tx, scope.TaskID); err != nil {
		return err
	}
	if d, _ := ctx.Value(dispositionContextKey{}).(*projectDisposition); d != nil {
		if err = dispositionQuiet(ctx, tx, scope.TaskID); err != nil {
			return err
		}
	}
	if err = persistStopScope(ctx, tx, scope); err != nil {
		return err
	}
	return tx.Commit()
}
