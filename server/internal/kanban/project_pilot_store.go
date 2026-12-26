package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The durable registration is distinct from the action authorization ledger.
// A revoked row remains as a tombstone so stale in-memory pilots cannot revive it.
func ensurePilotRegistration(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS project_pilot_registration (
 root_id TEXT PRIMARY KEY, actor_id TEXT NOT NULL, project_id TEXT NOT NULL,
 root_instance TEXT NOT NULL, task_id TEXT NOT NULL, binding_revision INTEGER NOT NULL,
 generation INTEGER NOT NULL, expires_ns INTEGER NOT NULL, revoked INTEGER NOT NULL DEFAULT 0)`)
	if err != nil {
		return err
	}
	// The archive and release must commit together, including when the archive
	// comes from the regular task UI. Unarchiving never restores a registration.
	_, err = db.ExecContext(ctx, `CREATE TRIGGER IF NOT EXISTS project_pilot_release_on_archive
 AFTER UPDATE OF archived_at ON tasks WHEN NEW.archived_at <> '' AND OLD.archived_at = ''
 BEGIN
  UPDATE project_pilot_registration SET revoked=1
  WHERE root_id=NEW.root_id AND task_id=NEW.id AND revoked=0;
 END`)
	return err
}

func readPilotRegistration(ctx context.Context, store *TaskStore, root string) (*ProjectDialogActionPilot, bool, error) {
	if err := ensurePilotRegistration(ctx, store.db); err != nil {
		return nil, false, err
	}
	p := &ProjectDialogActionPilot{}
	var expires int64
	var revoked bool
	err := store.db.QueryRowContext(ctx, `SELECT actor_id,root_id,project_id,root_instance,task_id,binding_revision,generation,expires_ns,revoked FROM project_pilot_registration WHERE root_id=?`, root).Scan(&p.ActorID, &p.RootID, &p.ProjectID, &p.RootInstance, &p.TaskID, &p.BindingRevision, &p.CutoverGeneration, &expires, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if revoked {
		return nil, true, nil
	}
	p.ExpiresAt = time.Unix(0, expires).UTC()
	return p, true, nil
}

func registerPilot(ctx context.Context, store *TaskStore, p *ProjectDialogActionPilot) error {
	if err := ensurePilotRegistration(ctx, store.db); err != nil {
		return err
	}
	// Expiry permits only the same actor and exact binding to explicitly renew.
	res, err := store.db.ExecContext(ctx, `INSERT INTO project_pilot_registration
 (root_id,actor_id,project_id,root_instance,task_id,binding_revision,generation,expires_ns,revoked)
 SELECT ?,?,?,?,?,?,?,?,0 WHERE EXISTS (
   SELECT 1 FROM tasks WHERE root_id=? AND id=? AND archived_at='')
 ON CONFLICT(root_id) DO UPDATE SET
 actor_id=excluded.actor_id,project_id=excluded.project_id,root_instance=excluded.root_instance,
 task_id=excluded.task_id,binding_revision=excluded.binding_revision,generation=excluded.generation,
 expires_ns=excluded.expires_ns,revoked=0 WHERE project_pilot_registration.revoked=1 OR
 (project_pilot_registration.expires_ns<=? AND project_pilot_registration.actor_id=excluded.actor_id
 AND project_pilot_registration.project_id=excluded.project_id AND project_pilot_registration.root_instance=excluded.root_instance
 AND project_pilot_registration.task_id=excluded.task_id AND project_pilot_registration.binding_revision=excluded.binding_revision
 AND project_pilot_registration.generation=excluded.generation)`, p.RootID, p.ActorID, p.ProjectID, p.RootInstance, p.TaskID, p.BindingRevision, p.CutoverGeneration, p.ExpiresAt.UnixNano(), p.RootID, p.TaskID, time.Now().UTC().UnixNano())
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("%w: registration already occupied", ErrProjectPilotControlPilotConflict)
	}
	return nil
}

func revokePilot(ctx context.Context, store *TaskStore, p *ProjectDialogActionPilot) error {
	if err := ensurePilotRegistration(ctx, store.db); err != nil {
		return err
	}
	res, err := store.db.ExecContext(ctx, `UPDATE project_pilot_registration SET revoked=1 WHERE root_id=? AND task_id=? AND actor_id=? AND project_id=? AND root_instance=? AND binding_revision=? AND generation=? AND expires_ns=? AND revoked=0`, p.RootID, p.TaskID, p.ActorID, p.ProjectID, p.RootInstance, p.BindingRevision, p.CutoverGeneration, p.ExpiresAt.UnixNano())
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("%w: pilot changed", ErrProjectPilotControlPilotConflict)
	}
	return nil
}
