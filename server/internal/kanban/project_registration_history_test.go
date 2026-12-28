package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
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
	if _, err := store.db.ExecContext(ctx, schemaProjectCutoverDDL); err != nil {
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

// Historical migration tests play the old writer against its original schema.
// Native fixtures and application builds never install it.
type historicalScopes struct{}

func (historicalScopes) resolve(ctx context.Context, store *TaskStore, root, task string) (*ProjectDialogActionPilot, bool, error) {
	return readPilotRegistration(ctx, store, root, task)
}
func (historicalScopes) tasks(ctx context.Context, store *TaskStore, root string) []string {
	if ensurePilotRegistration(ctx, store.db) != nil {
		return nil
	}
	rows, err := store.db.QueryContext(ctx, "SELECT task_id FROM project_pilot_registration WHERE root_id=? AND revoked=0 ORDER BY task_id", root)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) != nil {
			return nil
		}
		ids = append(ids, id)
	}
	return ids
}

const historicalRouteDDL = `CREATE TABLE IF NOT EXISTS project_task_cutover (
  root_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  project_id TEXT NOT NULL,
  context_key TEXT NOT NULL,
  owner_id TEXT NOT NULL,
  node_id TEXT NOT NULL,
  root_instance TEXT NOT NULL,
  binding_revision INTEGER NOT NULL,
  binding_task_id TEXT NOT NULL,
  session_key TEXT NOT NULL,
  owner_side TEXT NOT NULL CHECK (owner_side IN ('legacy','project')),
  phase TEXT NOT NULL CHECK (phase IN ('active','frozen')),
  generation INTEGER NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (root_id, task_id)
);
`

func historicalRouteFixture(t interface {
	Helper()
	Fatal(...any)
}, store *TaskStore) {
	t.Helper()
	if err := ensureProjectContextSchema(context.Background(), store.db); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(historicalRouteDDL + `DROP VIEW IF EXISTS project_task_routes;
 CREATE VIEW project_task_routes AS SELECT * FROM project_task_cutover;`); err != nil {
		t.Fatal(err)
	}
	store.scopeSource = historicalScopes{}
}

// SetProjectDialogActionPilot 仅用于注入进程内试点。nil 只能撤回这些注入项。
// 持久登记必须通过 ProjectPilotRevoke 指明项目、任务和代次。
func (s *Service) SetProjectDialogActionPilot(pilot *ProjectDialogActionPilot) error {
	if s == nil {
		return errors.New("project dialog action: service unavailable")
	}
	if pilot == nil {
		var injected, durable bool
		s.dialogPilots.Range(func(_, value any) bool {
			if value.(*ProjectDialogActionPilot).injected {
				injected = true
			} else {
				durable = true
			}
			return true
		})
		if durable || !injected {
			return fmt.Errorf("%w: use ProjectPilotRevoke for a durable registration", ErrProjectPilotControlPilotConflict)
		}
		s.dialogPilots.Range(func(key, value any) bool {
			if value.(*ProjectDialogActionPilot).injected {
				s.dialogPilots.CompareAndDelete(key, value)
			}
			return true
		})
		return nil
	}
	snapshot := *pilot
	snapshot.injected = true
	if strings.TrimSpace(snapshot.ActorID) == "" || strings.TrimSpace(snapshot.RootID) == "" ||
		strings.TrimSpace(snapshot.ProjectID) == "" || strings.TrimSpace(snapshot.RootInstance) == "" ||
		strings.TrimSpace(snapshot.TaskID) == "" || snapshot.BindingRevision < 1 ||
		snapshot.CutoverGeneration < 1 {
		return fmt.Errorf("%w: actor, root, project, instance, task, binding revision and cutover generation required",
			ErrProjectDialogActionPilotInvalid)
	}
	if current := s.projectDialogActionPilot(snapshot.RootID); current != nil && !current.injected {
		return ErrProjectPilotControlPilotConflict
	}
	s.dialogPilots.Store(snapshot.RootID, &snapshot)
	return nil
}
