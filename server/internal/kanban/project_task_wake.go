package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// A project subscription belongs to a specific cutover generation and main
// context. It is never a dispatch-session address.
type projectTaskWakeTarget struct {
	Kind       string `json:"kind"`
	ProjectID  string `json:"project_id"`
	Generation int64  `json:"generation"`
	Revision   int64  `json:"revision"`
}

func (s *Service) recoverProjectTaskWake(ctx context.Context, store *TaskStore, user string, now time.Time) error {
	var failures []error
	for _, task := range s.pilotTasks(ctx, store.root.ID) {
		if err := s.recoverSingleProjectTaskWake(ctx, store, user, now, task); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
func (s *Service) recoverSingleProjectTaskWake(ctx context.Context, store *TaskStore, user string, now time.Time, task string) error {
	pilot := s.taskPilot(store.root.ID, task)
	if pilot == nil {
		return nil
	}
	state, err := store.ProjectCutover().ResolveTask(ctx, store.root.ID, pilot.TaskID)
	if err != nil {
		if taskWakeCutoverHold(err) {
			return nil
		}
		return err
	}
	if state.Owner != ProjectCutoverSideProject || state.Phase != ProjectCutoverPhaseActive {
		return nil
	}
	main, err := store.ProjectCutover().ResolveMain(ctx, state.Binding)
	if err != nil {
		if taskWakeCutoverHold(err) {
			return nil
		}
		return err
	}
	status := s.taskPilotStatus(ctx, main, task)
	if !status.Eligible || status.TaskID != pilot.TaskID {
		return nil
	}
	if err := store.ProjectWait().ensure(); err != nil {
		return err
	}
	target, err := json.Marshal(projectTaskWakeTarget{Kind: "project_task_wake", ProjectID: main.ProjectID, Generation: state.Generation, Revision: main.Revision})
	if err != nil {
		return err
	}
	var cursor string
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A historical terminal row is not an active subscription. Reactivate
	// only when the task itself has resumed/reopened after an automatic close;
	// an explicit wait cancellation remains authoritative.
	var lastStatus, lastReason, lastCursor, lastWake string
	err = tx.QueryRowContext(ctx, `SELECT w.status,w.trigger_reason,w.cursor,
 COALESCE((SELECT q.status FROM project_wait_wakeups q WHERE q.wait_id=w.wait_id ORDER BY q.rowid DESC LIMIT 1),'')
 FROM project_waits w JOIN project_wait_conditions c ON c.wait_id=w.wait_id
 WHERE w.root_id=? AND w.owner_ref=? AND w.target_json=? AND c.source_kind=? AND c.source_id=?
 ORDER BY w.rowid DESC LIMIT 1`, store.root.ID, "project-task-wake:"+user, string(target), taskWakeSource, pilot.TaskID).Scan(&lastStatus, &lastReason, &lastCursor, &lastWake)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil {
		var active bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_waits w JOIN project_wait_conditions c ON c.wait_id=w.wait_id LEFT JOIN project_wait_wakeups q ON q.wait_id=w.wait_id AND q.status IN ('pending','claimed') WHERE w.root_id=? AND w.owner_ref=? AND w.target_json=? AND c.source_kind=? AND c.source_id=? AND (w.status='waiting' OR q.wakeup_id IS NOT NULL))`, store.root.ID, "project-task-wake:"+user, string(target), taskWakeSource, pilot.TaskID).Scan(&active); err != nil {
			return err
		}
		if active {
			return tx.Commit()
		}
		var status, archived, control string
		err = tx.QueryRowContext(ctx, `SELECT t.status,t.archived_at,COALESCE((SELECT type FROM task_events WHERE task_id=t.id AND type IN ('task_paused','resumed','task_failed','cancelled','completed','reopened') ORDER BY rowid DESC LIMIT 1),'') FROM tasks t WHERE t.root_id=? AND t.id=?`, store.root.ID, pilot.TaskID).Scan(&status, &archived, &control)
		if err != nil {
			return err
		}
		if archived != "" || (status != StatusPending && status != StatusRunning) || (control != "resumed" && control != "reopened") || state.UnresolvedClaims > 0 {
			return tx.Commit()
		}
		var unresolved bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_task_cutover_claims WHERE root_id=? AND task_id=? AND state IN ('claimed','unknown'))`, store.root.ID, pilot.TaskID).Scan(&unresolved); err != nil {
			return err
		}
		if unresolved {
			return tx.Commit()
		}
		switch {
		case lastStatus == "cancelled" && lastReason == "task inactive":
		case (lastStatus == "satisfied" || lastStatus == "exception") && lastWake == "cancelled":
		case (lastStatus == "satisfied" || lastStatus == "exception") && lastWake == "done" && control == "reopened":
		default:
			return tx.Commit()
		}
		// Only delivered events are acknowledged. A cancelled pending wake has
		// already advanced w.cursor but was never delivered and must be retried.
		var delivered string
		e := tx.QueryRowContext(ctx, `SELECT CASE WHEN q.run_id='' AND w.trigger_evidence_json<>'' THEN w.cursor ELSE q.change_version END
 FROM project_wait_wakeups q JOIN project_waits w ON w.wait_id=q.wait_id
 WHERE w.root_id=? AND w.owner_ref=? AND w.target_json=? AND q.source_kind=? AND q.source_id=? AND q.status='done'
 ORDER BY q.rowid DESC LIMIT 1`, store.root.ID, "project-task-wake:"+user, string(target), taskWakeSource, pilot.TaskID).Scan(&delivered)
		if e != nil && e != sql.ErrNoRows {
			return e
		}
		if e == nil {
			cursor = delivered
		} else if lastStatus == "cancelled" && lastWake == "" && lastCursor != "" {
			cursor = lastCursor
		}
	}
	// Read only this task's previous observer, and only when installing
	// a successor. Check pending delivery in the registration transaction.
	rows, err := store.taskWakeRowsFor(ctx, tx, user, pilot.TaskID)
	if err != nil {
		return err
	}
	var inherited string
	for _, row := range rows {
		if row.project != nil {
			continue
		}
		if row.wakeID != "" {
			return nil
		}
		if row.cursor != "" {
			inherited = row.cursor
		}
	}
	if cursor == "" {
		cursor = inherited
	}
	_, err = store.ProjectWait().insertWaitTx(ctx, tx, ProjectWaitRegistration{RootID: store.root.ID, ProjectID: main.ProjectID, SessionKey: main.SessionKey, OwnerRef: "project-task-wake:" + user, Mode: ProjectWaitModeAny, Target: target, Cursor: cursor, Conditions: []ProjectWaitConditionSpec{{ConditionID: "change", SourceKind: taskWakeSource, SourceID: pilot.TaskID}}}, now)
	if err != nil {
		return fmt.Errorf("register project task wake: %w", err)
	}
	return tx.Commit()
}

func (p *ProjectWaitStore) rearmProjectTaskWake(ctx context.Context, tx *sql.Tx, root, task string, r taskWakeRow, cursor string, now time.Time) error {
	// A late receipt may finish its old wake, but must not recreate a
	// subscription after the owner has frozen or changed generation.
	rec, ok, err := loadCutoverRecordTx(ctx, tx, root, task)
	if err != nil {
		return err
	}
	if !ok || rec.phase != ProjectCutoverPhaseActive || rec.owner != ProjectCutoverSideProject ||
		rec.generation != r.project.Generation || rec.binding.Revision != r.project.Revision ||
		rec.binding.ProjectID != r.project.ProjectID {
		return nil
	}
	// A processed batch can omit a stale item. Its wait cursor then still
	// names the prior facts. An unposted cancellation has no consumption.
	if r.RunID == "" || cursor == "" {
		var acknowledged string
		err = tx.QueryRowContext(ctx, `SELECT CASE WHEN ? THEN cursor ELSE json_extract(trigger_evidence_json,'$.prior_idle_cursor') END
 FROM project_waits WHERE wait_id=? AND trigger_change_version=? AND json_valid(trigger_evidence_json)
 AND json_type(trigger_evidence_json,'$.prior_idle_cursor')='text'`, cursor != "", r.waitID, r.cursor).Scan(&acknowledged)
		if err == nil {
			cursor = acknowledged
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	_, err = p.insertWaitTx(ctx, tx, ProjectWaitRegistration{RootID: root, ProjectID: r.project.ProjectID, SessionKey: r.target.SessionKey, OwnerRef: "project-task-wake:" + r.target.UserID, Mode: ProjectWaitModeAny, Target: r.projectTarget, Cursor: cursor, Conditions: []ProjectWaitConditionSpec{{ConditionID: "change", SourceKind: taskWakeSource, SourceID: task}}}, now)
	return err
}
