package kanban

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"
)

func ordinaryPermitStart(ctx context.Context) bool {
	_, ok := ctx.Value(grantReceiptKey{}).(*grantDispatch)
	return ok
}

// A one-time permit must not become an unattended queue entry after its caller
// has given up. Reserve capacity in the Run transaction or roll everything back.
func (store *TaskStore) reserveOrdinaryPermit(ctx context.Context, tx *sql.Tx, task string) error {
	if !ordinaryPermitStart(ctx) {
		return nil
	}
	now := time.Now().UTC()
	if err := gateProjectExecInTx(ctx, tx, task, now, nil); err != nil {
		if errors.Is(err, ErrProjectExecLimitReached) {
			return ErrProjectExecLimitReached
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ordinary_permit_starts(task_id) VALUES(?)`, task); err != nil {
		return err
	}
	return store.applyTaskStatusTx(ctx, tx, task, StatusRunning, false, now.Format(time.RFC3339Nano))
}

// No activation, user text or Router settings can turn an old queued message
// into permission to run. Only the server's ordinary creation marker qualifies.
func ordinaryInitialReady(ctx context.Context, store *TaskStore, id string) (bool, error) {
	var ready bool
	err := store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_events e
 JOIN message_queue m ON m.task_id=e.task_id AND m.id='project-initial-'||e.task_id
 WHERE e.type='task_created' AND e.task_id=? AND m.root_id=? AND m.state='queued'
 AND json_extract(m.payload_json,'$.ordinary_initial')=1 AND json_extract(e.payload_json,'$.ordinary_intake')=1)`, id, store.root.ID).Scan(&ready)
	return ready, err
}

func (s *Service) recoverOrdinaryStarts(ctx context.Context, store *TaskStore) error {
	if s.workflowNodeRunner() == nil {
		return nil
	}
	if err := ensureOrdinarySchema(ctx, store); err != nil {
		return err
	}
	if err := ensurePermitSchema(ctx, store); err != nil {
		return err
	}
	// Two crash windows: an immediate intent before Run creation, or a
	// committed Run before the first node. Later attempts belong to normal
	// workflow recovery. Explicitly deferred and one-time remote starts stay put.
	rows, err := store.db.QueryContext(ctx, `SELECT t.id,COALESCE(a.run_id,'') FROM tasks t
 JOIN task_events e ON e.task_id=t.id AND e.type='task_created'
 LEFT JOIN ordinary_launch_receipts a ON a.task_id=t.id AND a.root_id=t.root_id
 WHERE t.root_id=? AND t.archived_at='' AND t.status IN ('pending','running')
 AND json_valid(e.payload_json) AND json_extract(e.payload_json,'$.ordinary_intake')=1
 AND NOT EXISTS (SELECT 1 FROM ordinary_permit_starts p WHERE p.task_id=t.id AND a.run_id IS NOT NULL AND a.run_id=(SELECT k.runflow_id FROM task_execution_engines k WHERE k.task_id=t.id))
 AND NOT EXISTS (SELECT 1 FROM stop_scopes s WHERE s.task_id=t.id AND s.state IN ('sealed','confirmed'))
 AND NOT EXISTS (SELECT 1 FROM task_events x WHERE x.task_id=t.id AND x.type IN ('cancelled','task_failed','reopened','completed'))
 AND COALESCE((SELECT x.type FROM task_events x WHERE x.task_id=t.id AND x.type IN ('task_paused','resumed') ORDER BY x.rowid DESC LIMIT 1),'')<>'task_paused'
 AND ((a.run_id IS NULL AND COALESCE(json_extract(e.payload_json,'$.dispatch_intent.start_immediately'),1)=1
 AND EXISTS (SELECT 1 FROM message_queue m WHERE m.task_id=t.id AND m.id='project-initial-'||t.id AND m.state='queued'))
 OR (a.run_id IS NOT NULL AND EXISTS (SELECT 1 FROM task_execution_engines k JOIN runflows r ON r.id=k.runflow_id AND r.task_id=k.task_id
 WHERE k.task_id=t.id AND k.runflow_id=a.run_id AND r.revision=1 AND r.graph_hash=a.graph_hash)
 AND NOT EXISTS (SELECT 1 FROM runflow_nodes n WHERE n.run_id=a.run_id)
 AND NOT EXISTS (SELECT 1 FROM runflow_events x WHERE x.run_id=a.run_id)))`, store.root.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var candidates [][2]string
	for rows.Next() {
		var pair [2]string
		if err := rows.Scan(&pair[0], &pair[1]); err != nil {
			return err
		}
		candidates = append(candidates, pair)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range candidates {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if p[1] == "" {
			_, err = s.StartOrdinaryTask(ctx, store.root.ID, p[0])
		} else {
			err = s.WakeRunflow(ctx, store.root.ID, p[0], "ordinary_startup")
		}
		if err != nil {
			log.Printf("[kanban/recover] ordinary task=%s err=%v", p[0], err)
		}
	}
	return nil
}

func ensurePermitSchema(ctx context.Context, store *TaskStore) error {
	if _, err := store.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS ordinary_permit_starts(task_id TEXT PRIMARY KEY)`); err != nil {
		return err
	}
	_, err := store.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS ordinary_permit_dispatches(task_id TEXT PRIMARY KEY)`)
	return err
}

// recoverUnhandedOrdinaryPermit parks only the Run created by the initial
// one-time permit. No dispatch record means the runner handoff was never made.
func (s *Service) recoverUnhandedOrdinaryPermit(ctx context.Context, store *TaskStore, taskID, runID string) (bool, error) {
	var held bool
	err := store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ordinary_permit_starts p
 JOIN ordinary_launch_receipts a ON a.task_id=p.task_id
 WHERE p.task_id=? AND a.run_id=? AND NOT EXISTS (SELECT 1 FROM ordinary_permit_dispatches d WHERE d.task_id=p.task_id))`, taskID, runID).Scan(&held)
	if err != nil || !held {
		return held, err
	}
	nodes, err := store.ListOpenRunflowNodes(ctx, runID)
	if err != nil {
		return true, err
	}
	for _, n := range nodes {
		if n.Status == RunflowNodePending && n.PendingReason == RunflowNodePendingReasonRecoveryRequired {
			continue
		}
		if _, err := store.MarkRunflowNodeRecoveryPending(ctx, n, "ordinary_permit_not_dispatched"); err != nil {
			return true, err
		}
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return true, err
	}
	defer tx.Rollback()
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_execution_engines e
 JOIN ordinary_launch_receipts a ON a.task_id=e.task_id AND a.run_id=e.runflow_id
 JOIN ordinary_permit_starts p ON p.task_id=e.task_id
 WHERE e.task_id=? AND e.runflow_id=? AND NOT EXISTS (SELECT 1 FROM ordinary_permit_dispatches d WHERE d.task_id=e.task_id))`, taskID, runID).Scan(&active)
	if err != nil {
		return true, err
	}
	if !active {
		return false, nil
	}
	var recorded bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runflow_events WHERE run_id=? AND type='ordinary_permit_not_dispatched')`, runID).Scan(&recorded); err != nil {
		return true, err
	}
	if !recorded {
		if _, err = appendRunflowEventTx(ctx, tx, RunflowEvent{RunID: runID, Type: "ordinary_permit_not_dispatched", Payload: map[string]any{"reason": "startup_permit_expired_before_handoff"}}); err != nil {
			return true, err
		}
	}
	var status string
	if err = tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status); err != nil {
		return true, err
	}
	released := status == StatusRunning
	if released {
		if err = store.applyTaskStatusTx(ctx, tx, taskID, StatusPending, false, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return true, err
		}
	}
	if err = tx.Commit(); err != nil {
		return true, err
	}
	if released && store.onExecRelease != nil {
		store.onExecRelease(ctx, store.root.ID, taskID)
	}
	return true, nil
}
