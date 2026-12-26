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
	// Carry forward the ordinary observer's acknowledged fact. If it has an
	// outstanding claim, let that delivery settle before installing its successor.
	rows, err := store.taskWakeRows(ctx, user)
	if err != nil {
		return err
	}
	cursor := ""
	for _, row := range rows {
		if row.TaskID != pilot.TaskID || row.project != nil {
			continue
		}
		if row.wakeID != "" {
			return nil
		}
		if row.cursor != "" {
			cursor = row.cursor
		}
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_waits w JOIN project_wait_conditions c ON c.wait_id=w.wait_id WHERE w.root_id=? AND w.owner_ref=? AND w.target_json=? AND c.source_kind=? AND c.source_id=?)`, store.root.ID, "project-task-wake:"+user, string(target), taskWakeSource, pilot.TaskID).Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		_, err = store.ProjectWait().insertWaitTx(ctx, tx, ProjectWaitRegistration{RootID: store.root.ID, ProjectID: main.ProjectID, SessionKey: main.SessionKey, OwnerRef: "project-task-wake:" + user, Mode: ProjectWaitModeAny, Target: target, Cursor: cursor, Conditions: []ProjectWaitConditionSpec{{ConditionID: "change", SourceKind: taskWakeSource, SourceID: pilot.TaskID}}}, now)
		if err != nil {
			return fmt.Errorf("register project task wake: %w", err)
		}
	}
	return tx.Commit()
}

func (p *ProjectWaitStore) rearmProjectTaskWake(ctx context.Context, tx *sql.Tx, root, task string, r taskWakeRow, cursor string, now time.Time) error {
	_, err := p.insertWaitTx(ctx, tx, ProjectWaitRegistration{RootID: root, ProjectID: r.project.ProjectID, SessionKey: r.target.SessionKey, OwnerRef: "project-task-wake:" + r.target.UserID, Mode: ProjectWaitModeAny, Target: r.projectTarget, Cursor: cursor, Conditions: []ProjectWaitConditionSpec{{ConditionID: "change", SourceKind: taskWakeSource, SourceID: task}}}, now)
	return err
}
