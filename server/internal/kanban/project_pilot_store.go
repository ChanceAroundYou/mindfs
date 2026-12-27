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
	const schema = `CREATE TABLE IF NOT EXISTS project_pilot_registration (
 root_id TEXT NOT NULL, actor_id TEXT NOT NULL, project_id TEXT NOT NULL,
 root_instance TEXT NOT NULL, task_id TEXT NOT NULL, binding_revision INTEGER NOT NULL,
 generation INTEGER NOT NULL, expires_ns INTEGER NOT NULL, revoked INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(root_id,task_id))`
	// Obtain the writer lock before deciding whether this database needs an
	// upgrade. Keep a copy of v1 (including revoked leases) for offline rollback.
	var ready bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pragma_table_info('project_pilot_registration') WHERE name='task_id' AND pk=2) AND EXISTS(SELECT 1 FROM pragma_table_info('project_pilot_registration') WHERE name='owner_revision') AND EXISTS(SELECT 1 FROM sqlite_master WHERE type='trigger' AND name='project_pilot_release_on_archive')`).Scan(&ready); err != nil || ready {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, schema); err != nil {
		return err
	}
	var pk int
	if err = tx.QueryRowContext(ctx, `SELECT pk FROM pragma_table_info('project_pilot_registration') WHERE name='task_id'`).Scan(&pk); err != nil {
		return err
	}
	if pk == 0 {
		for _, q := range []string{
			"DROP TRIGGER IF EXISTS project_pilot_release_on_archive",
			"ALTER TABLE project_pilot_registration RENAME TO project_pilot_registration_v1",
			schema,
			"INSERT INTO project_pilot_registration SELECT root_id,actor_id,project_id,root_instance,task_id,binding_revision,generation,expires_ns,revoked FROM project_pilot_registration_v1",
		} {
			if _, err = tx.ExecContext(ctx, q); err != nil {
				return err
			}
		}
	}
	var hasRevision bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('project_pilot_registration') WHERE name='owner_revision')").Scan(&hasRevision); err != nil {
		return err
	}
	if !hasRevision {
		if _, err = tx.ExecContext(ctx, "ALTER TABLE project_pilot_registration ADD COLUMN owner_revision INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	// The archive and release must commit together, including when the archive
	// comes from the regular task UI. Unarchiving never restores a registration.
	_, err = tx.ExecContext(ctx, `CREATE TRIGGER IF NOT EXISTS project_pilot_release_on_archive
 AFTER UPDATE OF archived_at ON tasks WHEN NEW.archived_at <> '' AND OLD.archived_at = ''
 BEGIN
  UPDATE project_pilot_registration SET revoked=1
  WHERE root_id=NEW.root_id AND task_id=NEW.id AND revoked=0;
 END`)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func readPilotRegistration(ctx context.Context, store *TaskStore, root, task string) (*ProjectDialogActionPilot, bool, error) {
	if err := ensurePilotRegistration(ctx, store.db); err != nil {
		return nil, false, err
	}
	p := &ProjectDialogActionPilot{}
	var expires int64
	var revoked bool
	err := store.db.QueryRowContext(ctx, `SELECT actor_id,root_id,project_id,root_instance,task_id,binding_revision,generation,expires_ns,revoked,owner_revision FROM project_pilot_registration WHERE root_id=? AND task_id=?`, root, task).Scan(&p.ActorID, &p.RootID, &p.ProjectID, &p.RootInstance, &p.TaskID, &p.BindingRevision, &p.CutoverGeneration, &expires, &revoked, &p.ownerRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if revoked {
		return nil, true, nil
	}
	if p.ownerRevision == 0 {
		if expires <= 0 {
			return nil, true, ErrProjectDialogActionPilotInvalid
		}
		p.ExpiresAt = time.Unix(0, expires).UTC()
	} else if p.ownerRevision < 0 || expires != 0 {
		return nil, true, ErrProjectDialogActionPilotInvalid
	}
	return p, true, nil
}

func registerPilot(ctx context.Context, store *TaskStore, p *ProjectDialogActionPilot) error {
	if p == nil || p.ownerRevision < 0 || (p.ownerRevision == 0 && p.revision() <= 0) || (p.ownerRevision > 0 && !p.ExpiresAt.IsZero()) {
		return ErrProjectDialogActionPilotInvalid
	}
	if err := ensurePilotRegistration(ctx, store.db); err != nil {
		return err
	}
	if err := ensureProjectCutoverSchema(ctx, store.db); err != nil {
		return err
	}
	// Expiry permits only the same actor and exact binding to explicitly renew.
	res, err := store.db.ExecContext(ctx, `INSERT INTO project_pilot_registration
 (root_id,actor_id,project_id,root_instance,task_id,binding_revision,generation,expires_ns,owner_revision,revoked)
 SELECT ?,?,?,?,?,?,?,?,?,0 WHERE EXISTS (
   SELECT 1 FROM tasks WHERE root_id=? AND id=? AND archived_at='')
 AND NOT EXISTS (SELECT 1 FROM project_pilot_registration WHERE root_id=? AND revoked=0 AND
 (actor_id<>? OR project_id<>? OR root_instance<>? OR binding_revision<>?))
 AND (NOT EXISTS (SELECT 1 FROM project_task_cutover_claims WHERE root_id=? AND task_id=? AND state IN ('claimed','unknown'))
   OR EXISTS (SELECT 1 FROM project_pilot_registration WHERE root_id=? AND task_id=? AND revoked=0 AND owner_revision=0 AND expires_ns<=?
     AND actor_id=? AND project_id=? AND root_instance=? AND binding_revision=? AND generation=?))
 ON CONFLICT(root_id,task_id) DO UPDATE SET
 actor_id=excluded.actor_id,project_id=excluded.project_id,root_instance=excluded.root_instance,
 task_id=excluded.task_id,binding_revision=excluded.binding_revision,generation=excluded.generation,
 expires_ns=excluded.expires_ns,owner_revision=excluded.owner_revision,revoked=0 WHERE project_pilot_registration.revoked=1 OR
 (project_pilot_registration.owner_revision=0 AND project_pilot_registration.expires_ns<=? AND project_pilot_registration.actor_id=excluded.actor_id
 AND project_pilot_registration.project_id=excluded.project_id AND project_pilot_registration.root_instance=excluded.root_instance
 AND project_pilot_registration.task_id=excluded.task_id AND project_pilot_registration.binding_revision=excluded.binding_revision
 AND project_pilot_registration.generation=excluded.generation)`, p.RootID, p.ActorID, p.ProjectID, p.RootInstance, p.TaskID, p.BindingRevision, p.CutoverGeneration, p.expiryNS(), p.ownerRevision, p.RootID, p.TaskID, p.RootID, p.ActorID, p.ProjectID, p.RootInstance, p.BindingRevision, p.RootID, p.TaskID, p.RootID, p.TaskID, time.Now().UTC().UnixNano(), p.ActorID, p.ProjectID, p.RootInstance, p.BindingRevision, p.CutoverGeneration, time.Now().UTC().UnixNano())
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
	res, err := store.db.ExecContext(ctx, `UPDATE project_pilot_registration SET revoked=1 WHERE root_id=? AND task_id=? AND actor_id=? AND project_id=? AND root_instance=? AND binding_revision=? AND generation=? AND expires_ns=? AND owner_revision=? AND revoked=0`, p.RootID, p.TaskID, p.ActorID, p.ProjectID, p.RootInstance, p.BindingRevision, p.CutoverGeneration, p.expiryNS(), p.ownerRevision)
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

// Existing approval snapshots key a timed grant by its positive expiry.
// Owner identities use a disjoint namespace and change on every rebind.
func (p *ProjectDialogActionPilot) revision() int64 {
	if p.ownerRevision > 0 {
		return -p.ownerRevision
	}
	if p.ExpiresAt.IsZero() || p.ExpiresAt.UnixNano() <= 0 {
		return 0
	}
	return p.ExpiresAt.UnixNano()
}
func (p *ProjectDialogActionPilot) expiryNS() int64 {
	if p.ownerRevision > 0 {
		return 0
	}
	return p.ExpiresAt.UnixNano()
}
