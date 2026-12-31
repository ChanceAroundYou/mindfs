package mindfs

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// The owner can waive missing evidence, never live work. Check all attempts,
// including a review started against an older run.
func forceCloseIdle(ctx context.Context, svc *Service, s *TaskStore, t Task) ([]cancelledTargetControl, error) {
	if t.Status != StatusPending || t.ArchivedAt != "" {
		return nil, ErrWorkflowTurnActive
	}
	keys, err := s.TaskRuntimeSessionKeys(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		if svc.sessionRunning(key) {
			return nil, ErrTaskSessionRunning
		}
	}
	if err := forceCloseQuiet(ctx, s.db, t); err != nil {
		return nil, err
	}
	if _, err := forceClosePriorSeal(ctx, s.db, t); err != nil {
		return nil, err
	}
	e, _ := ctx.Value(projectEffectKey{}).(projectEffect)
	if err := forceCloseWriters(ctx, s.db, t, e.action); err != nil {
		return nil, err
	}
	return cancelledTargetControls(ctx, s.db, t, svc.ApprovalUser())
}

func forceCloseQuiet(ctx context.Context, q messageQueueExecer, t Task) error {
	if err := dispositionWorkQuiet(ctx, q, t.ID, false); err != nil {
		return err
	}
	var busy bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_completion WHERE task_id=? AND status='verifying')`, t.ID).Scan(&busy)
	if err != nil {
		return err
	}
	if busy {
		return fmt.Errorf("%w: completion_verifying", ErrWorkflowTurnActive)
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

// Older versions sealed completion before writing the task status. A crash
// could leave an empty operator seal that still cancels the next attempt.
// Keep the stop in effect. Only an explicit owner disposition can finish the
// parked card, and only for the same outcome with a matching cancellation.
func forceClosePriorSeal(ctx context.Context, q messageQueueExecer, t Task) (*StopScope, error) {
	seal, err := scanStopScope(q.QueryRowContext(ctx, stopScopeSelect+` WHERE task_id=? AND terminal=1 AND state IN ('sealed','confirmed') ORDER BY scope_id LIMIT 1`, t.ID))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	blocked := fmt.Errorf("%w: terminal_stop_conflict", ErrWorkflowTurnActive)
	if seal.ScopeID != "terminal:"+t.ID || seal.RootID != t.RootID || seal.Kind != stopScopeKindTerminal ||
		seal.Actor != "operator" || seal.TerminalStatus != StatusSuccess || seal.State != StopScopeStateSealed ||
		seal.ResultJSON != "{}" || !seal.ConfirmedAt.IsZero() || seal.UpdatedAt.IsZero() {
		return nil, blocked
	}
	var finished string
	err = q.QueryRowContext(ctx, `SELECT n.finished_at FROM tasks t
 JOIN task_execution_engines b ON b.task_id=t.id AND b.engine='workflow'
 JOIN runflows r ON r.task_id=t.id AND r.id=b.runflow_id
 JOIN runflow_nodes n ON n.run_id=r.id AND n.status='cancelled'
 JOIN runflow_events e ON e.run_id=n.run_id AND e.node_run_id=n.id AND e.node_id=n.node_id
 WHERE t.root_id=? AND t.id=? AND t.status='pending' AND t.last_error='终态停止待核实：旧执行或停止决定尚未收口'
 AND e.type=? AND e.created_at=n.finished_at AND json_extract(e.payload_json,'$.reason')='stop scope: '||?
 AND NOT EXISTS (SELECT 1 FROM stop_scopes s WHERE s.task_id=t.id AND s.scope_id<>? AND s.state IN ('sealed','confirmed') AND (s.terminal=1 OR s.created_at>=?))
 AND NOT EXISTS (SELECT 1 FROM runflows x JOIN runflow_nodes w ON w.run_id=x.id WHERE x.task_id=t.id AND w.status IN ('pending','running'))
 ORDER BY e.seq DESC LIMIT 1`, t.RootID, t.ID, WorkflowEventNodeCancelled, seal.ScopeID, seal.ScopeID, formatProjectTime(seal.UpdatedAt)).Scan(&finished)
	if err == sql.ErrNoRows || err == nil && !parseRouterTime(finished).After(seal.UpdatedAt) {
		return nil, blocked
	}
	if err != nil {
		return nil, err
	}
	return &seal, nil
}

// A separate terminal seal can survive rollback and be projected as a success
// by crash recovery. Use the status trigger inside this same transaction.
func (r *projectActionResume) forceClose(ctx context.Context, p projectCloseoutProposal, t Task) error {
	release, err := r.svc.acquireTaskFinish(t.RootID, t.ID)
	if err != nil {
		return err
	}
	defer release()
	if _, err = forceCloseIdle(ctx, r.svc, r.store, t); err != nil {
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
	controls, err := cancelledTargetControls(ctx, tx, t, r.ask.UserID)
	if err != nil {
		return err
	}
	prior, err := forceClosePriorSeal(ctx, tx, t)
	if err != nil {
		return err
	}
	now := r.store.nowTime().UTC()
	stamp := now.Format(time.RFC3339Nano)
	d := p.Args.Disposition
	summary := truncateSummary("负责人强制收口（未按常规验收） · " + d.Basis + " · 未验证项：" + d.Risk)
	res, err := tx.ExecContext(ctx, `UPDATE tasks SET status='success',completed_at=?,updated_at=?,archived_at=?,archive_dismissed_at='',result_summary=?,
 last_error=CASE WHEN last_error='终态停止待核实：旧执行或停止决定尚未收口' THEN '' ELSE last_error END
 WHERE id=? AND root_id=? AND status='pending' AND archived_at=''`, stamp, stamp, stamp, summary, t.ID, t.RootID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("%w: task status changed before archiving", ErrProjectActionSubmitConflict)
	}
	actor := "trigger"
	if prior != nil {
		actor = prior.Actor
		if err := insertTaskEvent(ctx, tx, TaskEvent{ID: newID("event"), TaskID: t.ID, Type: "project_prior_terminal_seal", Payload: eventPayload(map[string]any{"action_id": p.actionID(), "run_id": p.Args.RunID, "scope": prior}), CreatedAt: now}); err != nil {
			return err
		}
	}
	res, err = tx.ExecContext(ctx, `UPDATE stop_scopes SET state='confirmed',actor='project-owner',reason=?,confirmed_at=?,updated_at=? WHERE scope_id=? AND task_id=? AND state='sealed' AND terminal_status='success' AND actor=?`, summary, stamp, stamp, "terminal:"+t.ID, t.ID, actor)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("%w: terminal seal not created", ErrProjectActionSubmitConflict)
	}
	if err = recordDispositionTx(ctx, tx, t.ID, controls...); err != nil {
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
	var stopped bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_stops WHERE project_id=? AND node_id=? AND root_id=? AND (action_id=? OR action_id='') AND state='confirmed')`, p.Ref.ProjectID, p.Ref.NodeID, t.RootID, p.actionID()).Scan(&stopped)
	if err != nil {
		return err
	}
	if stopped {
		return ErrProjectActionSubmitRevoked
	}
	if err = forceCloseWriters(ctx, tx, t, p.actionID()); err != nil {
		return err
	}
	fresh, err := scanTask(tx.QueryRowContext(ctx, "SELECT "+taskSelectColumns+" FROM tasks WHERE id=?", t.ID))
	if err != nil {
		return err
	}
	run, err := projectBoundRunFrom(ctx, tx, t.ID)
	if err != nil {
		return fmt.Errorf("force close run binding: %w", err)
	}
	if runIDOf(run) != p.Args.RunID {
		return fmt.Errorf("%w: current run changed", ErrProjectActionSubmitConflict)
	}
	version, err := dispositionVersionFor(ctx, tx, fresh, run)
	if err != nil {
		return err
	}
	if version != p.Stamp {
		return fmt.Errorf("%w: disposition changed, refresh disposition_version", ErrProjectActionSubmitConflict)
	}
	return nil
}

// A wake, user instruction or event claims delivery, not permission to write.
// The dispatcher owns those receipts. Do not settle them here, and fail closed
// for all other active claims, including unrecognized or legacy producers.
func forceCloseWriters(ctx context.Context, q queryRower, t Task, own string) error {
	var busy bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM project_task_cutover_claims WHERE root_id=? AND task_id=? AND state='claimed' AND effect_id<>?
 AND NOT (side='project' AND (effect_id GLOB 'taskwake_?*' OR effect_id GLOB 'router-event:?*' OR effect_id GLOB 'task-instruction:?*')))`, t.RootID, t.ID, own).Scan(&busy)
	if err != nil {
		return err
	}
	if busy {
		return fmt.Errorf("%w: active execution claim", ErrWorkflowTurnActive)
	}
	return nil
}
