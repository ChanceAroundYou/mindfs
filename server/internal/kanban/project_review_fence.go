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
	root                string
	guardReport         bool
}

func readReviewFence(ctx context.Context, q queryRower, id, run string) (projectReviewFence, error) {
	f := projectReviewFence{task: id, run: run}
	present, err := projectExecTablePresent(ctx, q, "project_delivery_reviews")
	if err != nil || !present {
		return f, err
	}
	var receipts string
	err = q.QueryRowContext(ctx, `SELECT COALESCE(group_concat(entry,''),''),COALESCE(MAX(active),0) FROM (
 SELECT json_array(action_id,status,updated_at,error,findings_json,baseline_json,run_revision,graph_hash,selection_json) entry,status='running' active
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
	f.root = s.root.ID
	f.guardReport = p.Kind == "complete_task" || p.Kind == "record_acceptance" && (p.Args.OwnerDecision == nil || p.Args.OwnerDecision.Outcome == "complete")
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
	if got.task != want.task || got.revision != want.revision || got.active != want.active {
		return fmt.Errorf("%w: independent review changed, inspect current evidence", ErrProjectActionSubmitConflict)
	}
	if want.guardReport && got.revision != "" {
		return checkCurrentReportTx(ctx, tx, want.root, id, want.run)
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

func requireSettledReviews(ctx context.Context, s *TaskStore, t Task, run *Runflow) error {
	exists, err := projectExecTablePresent(ctx, s.db, "project_delivery_reviews")
	if err != nil || !exists {
		return err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT action_id,status FROM project_delivery_reviews WHERE task_id=? AND run_id=? AND status<>'passed'`, t.ID, runIDOf(run))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var action, status string
		if err := rows.Scan(&action, &status); err != nil {
			return err
		}
		if _, live := runningProjectDeliveryReviews.Load(t.RootID + "\x00" + action); status == "running" || live {
			return fmt.Errorf("%w: independent review required (status=running), wait for the original receipt", ErrWorkflowTurnActive)
		}
	}
	return rows.Err()
}
