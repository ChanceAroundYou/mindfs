package kanban

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// The owner can waive missing evidence, never live work. Check all attempts,
// including a review started against an older run.
func forceCloseIdle(ctx context.Context, svc *Service, s *TaskStore, t Task) error {
	if t.Status != StatusPending || t.ArchivedAt != "" {
		return ErrWorkflowTurnActive
	}
	keys, err := s.TaskRuntimeSessionKeys(ctx, t.ID)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if svc.sessionRunning(key) {
			return ErrTaskSessionRunning
		}
	}
	return forceCloseQuiet(ctx, s.db, t)
}

func forceCloseQuiet(ctx context.Context, q messageQueueExecer, t Task) error {
	if err := dispositionQuiet(ctx, q, t.ID); err != nil {
		return err
	}
	var busy bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM stop_scopes WHERE task_id=? AND terminal=1 AND state IN ('sealed','confirmed'))
 OR EXISTS(SELECT 1 FROM task_completion WHERE task_id=? AND status='verifying')`, t.ID, t.ID).Scan(&busy)
	if err != nil {
		return err
	}
	if busy {
		return ErrWorkflowTurnActive
	}
	for _, item := range []struct{ table, query string }{
		{"message_queue", "SELECT EXISTS(SELECT 1 FROM message_queue WHERE task_id=? AND state IN ('queued','pending_phase'))"},
		{"project_exec_queue", "SELECT EXISTS(SELECT 1 FROM project_exec_queue WHERE task_id=?)"},
	} {
		exists, err := projectExecTablePresent(ctx, q, item.table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if err = q.QueryRowContext(ctx, item.query, t.ID).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return fmt.Errorf("%w: %s", ErrWorkflowTurnActive, item.table)
		}
	}
	exists, err := projectExecTablePresent(ctx, q, "project_delivery_reviews")
	if err != nil || !exists {
		return err
	}
	rows, err := q.QueryContext(ctx, "SELECT action_id,status FROM project_delivery_reviews WHERE task_id=?", t.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var action, status string
		if err := rows.Scan(&action, &status); err != nil {
			return err
		}
		if _, live := runningProjectDeliveryReviews.Load(t.RootID + "\x00" + action); live || status == "running" {
			return fmt.Errorf("%w: independent review in progress", ErrWorkflowTurnActive)
		}
	}
	return rows.Err()
}

// A separate terminal seal can survive rollback and be projected as a success
// by crash recovery. Use the status trigger inside this same transaction.
func (r *projectActionResume) forceClose(ctx context.Context, p projectCloseoutProposal, t Task) error {
	release, err := r.svc.acquireTaskFinish(t.RootID, t.ID)
	if err != nil {
		return err
	}
	defer release()
	if err = forceCloseIdle(ctx, r.svc, r.store, t); err != nil {
		return err
	}
	if _, err = r.checkCloseoutTarget(ctx, p); err != nil {
		return err
	}
	tx, err := r.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = checkForceCloseTarget(ctx, tx, p, t); err != nil {
		return err
	}
	now := r.store.nowTime().UTC()
	stamp := now.Format(time.RFC3339Nano)
	d := p.Args.Disposition
	summary := truncateSummary("负责人强制收口（未按常规验收） · " + d.Basis + " · 未验证项：" + d.Risk)
	res, err := tx.ExecContext(ctx, `UPDATE tasks SET status='success',completed_at=?,updated_at=?,archived_at=?,archive_dismissed_at='',result_summary=? WHERE id=? AND root_id=? AND status='pending' AND archived_at=''`, stamp, stamp, stamp, summary, t.ID, t.RootID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrProjectActionSubmitConflict
	}
	res, err = tx.ExecContext(ctx, `UPDATE stop_scopes SET state='confirmed',actor='project-owner',reason=?,confirmed_at=?,updated_at=? WHERE scope_id=? AND task_id=? AND state='sealed' AND terminal_status='success' AND actor='trigger'`, summary, stamp, stamp, "terminal:"+t.ID, t.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrProjectActionSubmitConflict
	}
	if err = recordDispositionTx(ctx, tx, t.ID); err != nil {
		return err
	}
	if err = cancelArchivedProjectWaits(ctx, tx, t.RootID, t.ID, formatProjectWaitTime(now)); err != nil {
		return err
	}
	// Preserve the original report and verifier verdict. No acceptance item is
	// promoted to met, and a missing review never becomes a pass.
	_, err = tx.ExecContext(ctx, `INSERT INTO task_completion(task_id,run_id,status,decision_id,updated_at)
 VALUES(?,?,'completed',?,?) ON CONFLICT(task_id) DO UPDATE SET run_id=excluded.run_id,
 status=excluded.status,decision_id=excluded.decision_id,updated_at=excluded.updated_at`, t.ID, p.Args.RunID, p.Decision, stamp)
	if err != nil {
		return err
	}
	for _, kind := range []string{"completed", "archived"} {
		payload := eventPayload(map[string]any{"reason": summary, "force_close": true, "archived_at": stamp, "action_id": p.actionID(), "run_id": p.Args.RunID})
		if err = insertTaskEvent(ctx, tx, TaskEvent{ID: newID("event"), TaskID: t.ID, Type: kind, Payload: payload, CreatedAt: now}); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	r.svc.archiveRelatedSessions(ctx, r.store, t.RootID, t.ID)
	if r.svc.Runner != nil {
		if detail, err := r.store.GetDetail(ctx, t.ID); err == nil {
			r.svc.Runner.TaskUpdated(t.RootID, detail)
		}
	}
	return nil
}

func checkForceCloseTarget(ctx context.Context, tx *sql.Tx, p projectCloseoutProposal, t Task) error {
	route, ok, err := loadCutoverRecordTx(ctx, tx, t.RootID, t.ID)
	if err != nil {
		return err
	}
	if !ok || route.generation != p.Generation || route.binding.OwnerID != p.Owner || route.binding.ProjectID != p.Ref.ProjectID || route.binding.Revision != p.Ref.Revision || route.binding.RootInstance != p.Ref.RootInstance || route.owner != ProjectCutoverSideProject || route.phase != "active" {
		return ErrProjectActionNotAuthorized
	}
	status, err := verifyCutoverTaskBindingTx(ctx, tx, t.RootID, t.ID, route.binding)
	if err != nil {
		return err
	}
	if status != StatusPending {
		return ErrWorkflowTurnActive
	}
	if err = forceCloseQuiet(ctx, tx, t); err != nil {
		return err
	}
	var stale bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_stops WHERE project_id=? AND node_id=? AND root_id=? AND action_id=? AND state='confirmed')
 OR COALESCE((SELECT runflow_id FROM task_execution_engines WHERE task_id=?),'')<>?
 OR EXISTS(SELECT 1 FROM project_task_cutover_claims WHERE task_id=? AND effect_id<>? AND state='claimed')`, p.Ref.ProjectID, p.Ref.NodeID, t.RootID, p.actionID(), t.ID, p.Args.RunID, t.ID, p.actionID()).Scan(&stale)
	if err != nil {
		return err
	}
	if stale {
		return ErrProjectActionSubmitConflict
	}
	fresh, err := scanTask(tx.QueryRowContext(ctx, "SELECT "+taskSelectColumns+" FROM tasks WHERE id=?", t.ID))
	if err != nil {
		return err
	}
	var run *Runflow
	if p.Args.RunID != "" {
		run, err = scanRunflow(tx.QueryRowContext(ctx, "SELECT "+runflowColumns+" FROM runflows WHERE id=? AND task_id=?", p.Args.RunID, t.ID))
		if err != nil {
			return err
		}
	}
	version, err := dispositionVersionFor(ctx, tx, fresh, run)
	if err != nil {
		return err
	}
	if version != p.Stamp {
		return ErrProjectActionSubmitConflict
	}
	return nil
}
