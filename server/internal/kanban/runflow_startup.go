package kanban

import "fmt"

// Switch the whole namespace together before the canonical schema is created.
// SQLite rejects conflicting destinations; never pick one history silently.
func (s *TaskStore) upgradeRunflowNames() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, pair := range [][2]string{
		{"workflow_runs", "runflows"},
		{"workflow_node_runs", "runflow_nodes"},
		{"workflow_run_events", "runflow_events"},
	} {
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)`, pair[0]).Scan(&exists); err != nil {
			return err
		}
		if exists {
			if _, err := tx.Exec(`ALTER TABLE ` + pair[0] + ` RENAME TO ` + pair[1]); err != nil {
				return fmt.Errorf("upgrade %s: %w", pair[0], err)
			}
		}
	}
	var oldBinding bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('task_execution_engines') WHERE name='workflow_run_id')`).Scan(&oldBinding); err != nil {
		return err
	}
	if oldBinding {
		if _, err := tx.Exec(`ALTER TABLE task_execution_engines RENAME COLUMN workflow_run_id TO runflow_id`); err != nil {
			return fmt.Errorf("upgrade engine binding: %w", err)
		}
	}
	return tx.Commit()
}
