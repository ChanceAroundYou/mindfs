package kanban

import (
	"context"
	"database/sql"
	"errors"
)

// Project ownership is derived from the same project and task contexts as the
// conversation. There is no writable per-card grant. Historical exceptions are
// imported once, solely to preserve stops and the identity of in-flight effects.
const nativeTaskRouteDDL = `
CREATE TABLE IF NOT EXISTS project_route_history(
 root_id TEXT NOT NULL,task_id TEXT NOT NULL,project_id TEXT NOT NULL,
 root_instance TEXT NOT NULL,revision INTEGER NOT NULL,
 generation INTEGER NOT NULL,receipt_revision INTEGER NOT NULL,legacy_actor TEXT NOT NULL,legacy_expiry INTEGER NOT NULL,stopped INTEGER NOT NULL,
 PRIMARY KEY(root_id,task_id));
CREATE VIEW IF NOT EXISTS project_task_routes AS
SELECT c.root_id,c.task_id,c.project_id,c.context_key,c.owner_id,c.node_id,c.root_instance,
 c.revision AS binding_revision,c.task_id AS binding_task_id,c.session_key,
 'project' AS owner_side, CASE WHEN h.stopped<>0 THEN 'frozen' ELSE 'active' END AS phase,
 COALESCE(h.generation,c.revision) AS generation,c.created_at,c.updated_at,
 COALESCE(NULLIF(h.receipt_revision,0),c.revision) AS receipt_revision
FROM project_contexts c
JOIN project_owners o USING(project_id,owner_id,node_id,root_id,root_instance,revision)
JOIN project_contexts m USING(project_id,owner_id,node_id,root_id,root_instance,revision)
LEFT JOIN project_route_history h ON h.root_id=c.root_id AND h.task_id=c.task_id
 AND h.project_id=c.project_id AND h.root_instance=c.root_instance AND h.revision=c.revision
WHERE c.task_id<>'' AND c.context_key='task-'||c.task_id
 AND m.context_key='project-main' AND m.task_id=''
 AND NOT EXISTS (SELECT 1 FROM project_contexts x WHERE x.root_id=c.root_id AND x.task_id=c.task_id
 AND (x.project_id<>c.project_id OR x.context_key<>c.context_key));`

func ensureNativeTaskRoutes(ctx context.Context, db *sql.DB) error {
	const dropLegacyTrigger = "DROP TRIGGER IF EXISTS project_pilot_release_on_archive"
	var ready, legacyTrigger bool
	if err := db.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM sqlite_master WHERE type IN ('table','view') AND name='project_task_routes'),
 EXISTS(SELECT 1 FROM sqlite_master WHERE type='trigger' AND name='project_pilot_release_on_archive')`).Scan(&ready, &legacyTrigger); err != nil {
		return err
	}
	if ready {
		// An older binary can recreate the archive trigger after migration.
		// Never import its registration rows a second time.
		if !legacyTrigger {
			return nil
		}
		// Only native routes expose receipt_revision. A legacy route
		// projection still relies on the trigger to release registrations.
		var native bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM pragma_table_info('project_task_routes') WHERE name='receipt_revision')`).Scan(&native); err != nil {
			return err
		}
		if native {
			_, err := db.ExecContext(ctx, dropLegacyTrigger)
			return err
		}
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, schemaProjectCutoverDDL+nativeTaskRouteDDL); err != nil {
		return err
	}
	if exists, err := projectExecTablePresent(ctx, tx, "project_task_cutover"); err != nil {
		return err
	} else if exists {
		// Reopening an archived task must not reissue an explicitly revoked grant.
		// Old rows cannot distinguish those two cases, so retain an ambiguous stop.
		join, receipt, stopped, legacy := "", "0", "0", "'',0"
		if has, err := projectExecTablePresent(ctx, tx, "project_pilot_registration"); err != nil {
			return err
		} else if has {
			join = " LEFT JOIN project_pilot_registration p ON p.root_id=c.root_id AND p.task_id=c.task_id AND p.project_id=c.project_id AND p.root_instance=c.root_instance AND p.binding_revision=c.binding_revision AND p.generation=c.generation "
			legacy = "COALESCE(p.actor_id,''),COALESCE(p.expires_ns,0)"
			stopped = "COALESCE(p.revoked,0)"
			var col bool
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('project_pilot_registration') WHERE name='owner_revision')`).Scan(&col); err != nil {
				return err
			}
			if col {
				receipt = "COALESCE(p.owner_revision,0)"
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO project_route_history
   SELECT c.root_id,c.task_id,c.project_id,c.root_instance,c.binding_revision,c.generation,`+receipt+`,`+legacy+`,
     CASE WHEN `+stopped+` OR c.owner_side<>'project' THEN 1 WHEN c.phase='frozen' THEN 2 ELSE 0 END
   FROM project_task_cutover c `+join)
		if err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, dropLegacyTrigger); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) resolveTaskBinding(ctx context.Context, store *TaskStore, root, task string) (*ProjectDialogActionPilot, bool, error) {
	if store.scopeSource != nil {
		return store.scopeSource.resolve(ctx, store, root, task)
	}
	if err := ensureProjectContextSchema(ctx, store.db); err != nil {
		return nil, false, err
	}
	p := &ProjectDialogActionPilot{RootID: root, TaskID: task, ActorID: s.ApprovalUser()}
	var phase, archived string
	err := store.db.QueryRowContext(ctx, `SELECT c.project_id,c.root_instance,c.binding_revision,c.generation,
 c.receipt_revision,c.phase,t.archived_at FROM project_task_routes c JOIN tasks t ON c.root_id=t.root_id AND c.task_id=t.id
 WHERE c.root_id=? AND c.task_id=?`, root, task).Scan(&p.ProjectID, &p.RootInstance, &p.BindingRevision, &p.CutoverGeneration, &p.ownerRevision, &phase, &archived)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if phase != "active" || archived != "" || p.ActorID == "" {
		return nil, true, nil
	}
	return p, true, nil
}

// ProjectTaskRoute is a point-in-time check of the current task and project
// contexts. It carries no authority and cannot be renewed or changed.
type ProjectTaskRoute struct {
	RootID, TaskID       string
	Owner                ProjectCutoverSide
	Phase                ProjectCutoverPhase
	Generation, Revision int64
	Eligible             bool
}

func (s *Service) ProjectTaskRoute(ctx context.Context, root, id string) (ProjectTaskRoute, error) {
	var r ProjectTaskRoute
	store, err := s.taskStore(root)
	if err != nil {
		return r, err
	}
	state, err := store.ProjectCutover().ResolveTask(ctx, root, id)
	if err != nil {
		return r, err
	}
	r = ProjectTaskRoute{RootID: root, TaskID: id, Owner: state.Owner, Phase: state.Phase, Generation: state.Generation}
	if state.Owner != ProjectCutoverSideProject || state.Phase != ProjectCutoverPhaseActive {
		return r, nil
	}
	main, err := store.ProjectCutover().ResolveMain(ctx, state.Binding)
	if err != nil {
		return r, err
	}
	scope := s.taskPilot(root, id)
	if scope == nil {
		return r, nil
	}
	status := s.taskPilotStatus(ctx, main, id)
	r.Eligible = status.Eligible && status.CutoverGeneration == state.Generation && scope == s.taskPilot(root, id)
	r.Revision = scope.revision()
	return r, nil
}

// Only a historical pause (2) can be lifted by ordinary task start/resume.
// Revocations and ambiguous rollbacks (1) are never converted into permission.
// No fresh task ever writes a history row.
func resumeMigratedProjectPause(ctx context.Context, store *TaskStore, task Task) error {
	exists, err := projectExecTablePresent(ctx, store.db, "project_route_history")
	if err != nil || !exists {
		return err
	}
	var stopped int
	err = store.db.QueryRowContext(ctx, `SELECT h.stopped FROM project_route_history h
 JOIN project_task_routes r ON r.root_id=h.root_id AND r.task_id=h.task_id AND r.project_id=h.project_id
 AND r.root_instance=h.root_instance AND r.binding_revision=h.revision AND r.generation=h.generation
 WHERE h.root_id=? AND h.task_id=? AND h.stopped<>0`, store.root.ID, task.ID).Scan(&stopped)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if stopped != 2 || task.ArchivedAt != "" || task.Status != StatusPending {
		return ErrProjectCutoverFrozen
	}
	result, err := store.db.ExecContext(ctx, `UPDATE project_route_history AS h SET stopped=0
 WHERE h.root_id=? AND h.task_id=? AND h.stopped=2
 AND EXISTS(SELECT 1 FROM project_task_routes r JOIN tasks t ON t.id=r.task_id AND t.root_id=r.root_id
 WHERE r.root_id=h.root_id AND r.task_id=h.task_id AND r.project_id=h.project_id AND r.root_instance=h.root_instance
 AND r.binding_revision=h.revision AND r.generation=h.generation AND t.status='pending' AND t.archived_at='')
 AND NOT EXISTS(SELECT 1 FROM project_task_cutover_claims a WHERE a.root_id=h.root_id AND a.task_id=h.task_id AND a.state<>'resolved')`, store.root.ID, task.ID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrProjectCutoverFrozen
	}
	return nil
}
