package mindfs

import (
	"context"
	"fmt"
)

// BindUnambiguousLegacyTasks adopts only cards with no historical execution or
// message evidence. Any uncertain card remains unbound and is returned to the
// caller for explicit handling. All checks and bindings share one transaction.
func (s *Service) BindUnambiguousLegacyTasks(ctx context.Context, main ProjectContext) ([]string, error) {
	store, err := s.taskStore(main.RootID)
	if err != nil {
		return nil, err
	}
	if err = ensureProjectContextSchema(ctx, store.db); err != nil {
		return nil, err
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS project_auto_owner_scans (root_id TEXT NOT NULL, project_id TEXT NOT NULL, root_instance TEXT NOT NULL, revision INTEGER NOT NULL, PRIMARY KEY(root_id,project_id,root_instance,revision))`); err != nil {
		return nil, err
	}
	var scanned bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_auto_owner_scans WHERE root_id=? AND project_id=? AND root_instance=? AND revision=?)`, main.RootID, main.ProjectID, main.RootInstance, main.Revision).Scan(&scanned); err != nil {
		return nil, err
	}
	if scanned {
		return nil, nil
	}
	var conflict bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_contexts WHERE root_id=? AND (project_id<>? OR node_id<>? OR root_instance<>? OR revision<>?))`, main.RootID, main.ProjectID, main.NodeID, main.RootInstance, main.Revision).Scan(&conflict); err != nil {
		return nil, err
	}
	if conflict {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,status FROM tasks WHERE root_id=? AND archived_at='' AND NOT EXISTS (SELECT 1 FROM project_contexts c WHERE c.root_id=tasks.root_id AND c.task_id=tasks.id) ORDER BY id`, main.RootID)
	if err != nil {
		return nil, err
	}
	type candidate struct{ id, status string }
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err = rows.Scan(&c.id, &c.status); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, c)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	// A row in any of these tables is evidence we cannot safely infer ownership.
	tables := []string{"runflows", "task_execution_engines", "stop_scopes", "task_activities", "message_queue", "router_decisions", "router_task_state", "router_events", "project_task_cutover_claims", "project_route_history", "project_task_cutover", "project_pilot_registration", "continue_requests"}
	present := make([]string, 0, len(tables))
	for _, table := range tables {
		var exists bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)`, table).Scan(&exists); err != nil {
			return nil, err
		}
		if exists {
			present = append(present, table)
		}
	}
	var blocked, bound []string
	for _, c := range candidates {
		safe := c.status != "running"
		for _, table := range present {
			// Finished ordinary cards may retain consumed activity records.
			if table == "task_activities" && c.status != "pending" {
				continue
			}
			var exists bool
			// Table names are fixed constants above. A missing task_id column fails closed.
			err = tx.QueryRowContext(ctx, fmt.Sprintf(`SELECT EXISTS(SELECT 1 FROM %s WHERE task_id=?)`, table), c.id).Scan(&exists)
			if err != nil {
				return nil, err
			}
			if exists {
				safe = false
				break
			}
		}
		if !safe {
			blocked = append(blocked, c.id)
			continue
		}
		if err = bindProjectIntakeTx(ctx, tx, main, c.id); err != nil {
			return nil, err
		}
		bound = append(bound, c.id)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO project_auto_owner_scans(root_id,project_id,root_instance,revision) VALUES(?,?,?,?)`, main.RootID, main.ProjectID, main.RootInstance, main.Revision); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	for _, id := range bound {
		if err = s.SyncBoundProjectTaskIndex(ctx, main, id); err != nil {
			return blocked, err
		}
	}
	return blocked, nil
}
