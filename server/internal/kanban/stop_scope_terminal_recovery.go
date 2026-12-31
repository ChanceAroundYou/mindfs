package kanban

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// reconcileInterruptedTerminalScopes projects an operator's persisted terminal
// decision only when the current workflow and all known writers are settled.
// The predicate and event are committed with the projection, so a second
// recovery cannot repeat the effect or authorize an old attempt.
func (s *Service) reconcileInterruptedTerminalScopes(ctx context.Context, store *TaskStore) error {
	rows, err := store.db.QueryContext(ctx, `SELECT t.id FROM tasks t JOIN stop_scopes s ON s.scope_id='terminal:'||t.id WHERE t.root_id=? AND s.root_id=t.root_id AND s.task_id=t.id AND t.status IN ('pending','running') AND s.terminal=1 AND s.state IN ('sealed','confirmed') ORDER BY t.id`, store.root.ID)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, id := range ids {
		if err := reconcileInterruptedTerminalScope(ctx, store, id); err != nil {
			return fmt.Errorf("reconcile terminal scope %s: %w", id, err)
		}
	}
	return nil
}

func reconcileInterruptedTerminalScope(ctx context.Context, store *TaskStore, id string) error {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE tasks SET
 status=(SELECT terminal_status FROM stop_scopes WHERE scope_id='terminal:'||tasks.id),
 completed_at=?, updated_at=?,
 last_error=CASE WHEN last_error='终态停止待核实：旧执行或停止决定尚未收口' THEN '' ELSE last_error END,
 result_summary=COALESCE(NULLIF((SELECT TRIM(reason) FROM stop_scopes WHERE scope_id='terminal:'||tasks.id),''),result_summary)
 WHERE root_id=? AND id=? AND status IN ('pending','running')
 AND EXISTS (SELECT 1 FROM stop_scopes s WHERE s.scope_id='terminal:'||tasks.id AND s.task_id=tasks.id AND s.root_id=tasks.root_id AND s.kind='terminal' AND s.actor='operator' AND s.terminal=1 AND s.state='confirmed' AND s.terminal_status IN ('success','cancelled'))
 AND NOT EXISTS (SELECT 1 FROM stop_scopes s WHERE s.task_id=tasks.id AND s.terminal=1 AND s.state IN ('sealed','confirmed') AND (s.scope_id<>'terminal:'||tasks.id OR s.terminal_status<>(SELECT terminal_status FROM stop_scopes WHERE scope_id='terminal:'||tasks.id)))
 AND NOT EXISTS (SELECT 1 FROM stop_scopes newer JOIN stop_scopes original ON original.scope_id='terminal:'||tasks.id WHERE newer.task_id=tasks.id AND newer.scope_id<>original.scope_id AND newer.state IN ('sealed','confirmed') AND newer.created_at>original.created_at)
 AND EXISTS (SELECT 1 FROM task_execution_engines e JOIN runflows r ON r.id=e.runflow_id AND r.task_id=e.task_id WHERE e.task_id=tasks.id AND e.engine='workflow')
 AND NOT EXISTS (SELECT 1 FROM runflow_nodes n JOIN runflows r ON r.id=n.run_id WHERE r.task_id=tasks.id AND n.status IN ('pending','running'))
 AND NOT EXISTS (SELECT 1 FROM stop_scope_workers w WHERE w.task_id=tasks.id AND w.state<>'revoked')
 AND NOT EXISTS (SELECT 1 FROM stop_scope_external_jobs j WHERE j.task_id=tasks.id AND j.resource_held<>0)`, now, now, store.root.ID, id)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed == 0 {
		// A sealed but unresolved decision is parked with an explicit reason.
		// The seal stays active and continues to block all dispatch paths.
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET status='pending', last_error='终态停止待核实：旧执行或停止决定尚未收口', updated_at=?
WHERE root_id=? AND id=? AND (status='running' OR (status='pending' AND last_error='')) AND EXISTS (SELECT 1 FROM stop_scopes s WHERE s.root_id=tasks.root_id AND s.task_id=tasks.id AND s.terminal=1 AND s.state IN ('sealed','confirmed'))`, now, store.root.ID, id); err != nil {
			return err
		}
	}
	if changed != 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_events(id,task_id,type,payload_json,created_at) VALUES(?,?,'terminal_scope_reconciled','{}',?)`, newID("event"), id, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReopenTask 仅对已提交终态的卡解除停止保护并清除归档标记。
// 保留 started_at、历史 Run、回复与结果摘要，恢复到待处理状态。
func (s *TaskStore) ReopenTask(ctx context.Context, taskID string) error {
	return s.reopenTask(ctx, taskID, "")
}

func (s *TaskStore) reopenTask(ctx context.Context, taskID, reason string) error {
	if err := ensureStopScopeSchema(ctx, s.db); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.now().UTC().Format(time.RFC3339Nano)
	taskID = strings.TrimSpace(taskID)
	// Record the actual transition in the same transaction as the status.
	// A second reopen of a pending task inserts nothing.
	if _, err = tx.ExecContext(ctx, `INSERT INTO task_events (id,task_id,type,payload_json,created_at)
 SELECT ?,id,'reopened',json_object('from',status,'to','pending','reason',?),?
 FROM tasks WHERE id=? AND status IN ('success','cancelled')`,
		newID("event"), strings.TrimSpace(reason), now, taskID); err != nil {
		return err
	}
	// Only an explicit reopen of a committed terminal task can lift its seal.
	if _, err = tx.ExecContext(ctx, `UPDATE stop_scopes SET state='reauthorized', updated_at=?
WHERE task_id=? AND terminal=1 AND state IN ('sealed','confirmed')
AND EXISTS (SELECT 1 FROM tasks WHERE id=? AND status IN ('success','cancelled'))`, now, taskID, taskID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE tasks SET status=?, completed_at='', archived_at='', archive_dismissed_at='', updated_at=? WHERE id=? AND status IN ('success','cancelled')`, StatusPending, now, taskID); err != nil {
		return err
	}
	return tx.Commit()
}
