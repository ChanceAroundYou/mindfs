package mindfs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// bindProjectIntakeTx validates the authoritative main binding in the same
// write transaction as task creation, then records its task context.
func bindProjectIntakeTx(ctx context.Context, tx *sql.Tx, main ProjectContext, taskID string) error {
	var valid bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_contexts m JOIN project_owners o USING(project_id,owner_id,node_id,root_id,root_instance,revision) WHERE m.project_id=? AND m.context_key='project-main' AND m.task_id='' AND m.owner_id=? AND m.node_id=? AND m.root_id=? AND m.root_instance=? AND m.revision=? AND m.session_key=?)`, main.ProjectID, main.OwnerID, main.NodeID, main.RootID, main.RootInstance, main.Revision, main.SessionKey).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return errors.New("project main binding changed")
	}
	key := ProjectTaskContextKey(taskID)
	session := RouterSessionKeyForProjectContext(main.ProjectID, key)
	now := formatProjectTime(time.Now().UTC())
	if _, err = tx.ExecContext(ctx, `INSERT INTO project_contexts(project_id,context_key,owner_id,node_id,root_id,root_instance,revision,task_id,session_key,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(project_id,context_key) DO NOTHING`, main.ProjectID, key, main.OwnerID, main.NodeID, main.RootID, main.RootInstance, main.Revision, taskID, session, now, now); err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_contexts WHERE project_id=? AND context_key=? AND owner_id=? AND node_id=? AND root_id=? AND root_instance=? AND revision=? AND task_id=? AND session_key=? AND NOT EXISTS(SELECT 1 FROM project_contexts other WHERE other.root_id=? AND other.task_id=? AND (other.project_id<>? OR other.context_key<>?)))`, main.ProjectID, key, main.OwnerID, main.NodeID, main.RootID, main.RootInstance, main.Revision, taskID, session, main.RootID, taskID, main.ProjectID, key).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return errors.New("project task binding conflict")
	}
	return nil
}

// SyncBoundProjectTaskIndex publishes the already committed binding to the
// existing owner index, without rewriting it or accepting a stale generation.
func (s *Service) SyncBoundProjectTaskIndex(ctx context.Context, main ProjectContext, taskID string) error {
	check := func() error {
		current, ok, err := s.ResolveProjectContext(ctx, main.RootID, main.ProjectID, ProjectMainContextKey)
		if err != nil {
			return err
		}
		if !ok || current != main {
			return errors.New("project main binding changed")
		}
		store, err := s.taskStore(main.RootID)
		if err != nil {
			return err
		}
		var ownerCurrent bool
		if err := store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_owners WHERE project_id=? AND owner_id=? AND node_id=? AND root_id=? AND root_instance=? AND revision=?)`, main.ProjectID, main.OwnerID, main.NodeID, main.RootID, main.RootInstance, main.Revision).Scan(&ownerCurrent); err != nil {
			return err
		}
		if !ownerCurrent {
			return errors.New("project owner binding changed")
		}
		bound, ok, err := s.ProjectContextForTask(ctx, main.RootID, taskID)
		if err != nil {
			return err
		}
		if !ok || bound.Ref != main.Ref || bound.OwnerID != main.OwnerID || bound.ContextKey != ProjectTaskContextKey(taskID) {
			return errors.New("project task binding changed")
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	if port := s.projectOwnerIndexPort(); port != nil {
		if err := port.AssignProjectOwner(main.Ref, main.OwnerID); err != nil {
			return err
		}
		if err := port.BindProjectContext(main.Ref, ProjectTaskContextKey(taskID)); err != nil {
			return err
		}
	}
	return check()
}

// ProjectTaskIntakeProposalExists recognizes the original durable proposal
// after a crash between posting it and marking intake complete.
func (s *Service) ProjectTaskIntakeProposalExists(ctx context.Context, main ProjectContext, taskID, instruction string) (bool, error) {
	current, found, err := s.ResolveProjectContext(ctx, main.RootID, main.ProjectID, ProjectMainContextKey)
	if err != nil {
		return false, err
	}
	if !found || current != main {
		return false, errors.New("project main binding changed")
	}
	store, err := s.taskStore(main.RootID)
	if err != nil {
		return false, err
	}
	if err = ensureProjectDialogSchema(ctx, store.db); err != nil {
		return false, err
	}
	body := fmt.Sprintf("请为当前任务 task_id=%s 提出工作流。只向 router_start_runflow 提交该任务，根据实际回执继续。任务要求如下。\n%s", taskID, instruction)
	var exists bool
	err = store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_dialog_messages WHERE root_id=? AND project_id=? AND context_key=? AND owner_id=? AND origin=? AND source='pilot' AND timeline=? AND body=? AND client_message_id LIKE 'pilot-%')`, main.RootID, main.ProjectID, main.ContextKey, main.OwnerID, ProjectDialogOriginUser, "task-"+taskID, body).Scan(&exists)
	return exists, err
}
