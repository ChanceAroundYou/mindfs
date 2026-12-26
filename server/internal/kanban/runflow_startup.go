package kanban

import (
	"database/sql"
	"fmt"
)

// Switch the whole namespace together before the canonical schema is created.
// SQLite rejects conflicting destinations; never pick one history silently.
func (s *TaskStore) upgradeRunflowNames() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	pairs := [][2]string{
		{"workflow_runs", "runflows"},
		{"workflow_node_runs", "runflow_nodes"},
		{"workflow_run_events", "runflow_events"},
	}
	if err := retireEmptyRunflowDuplicates(tx, pairs); err != nil {
		return err
	}
	for _, pair := range pairs {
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

// Some edge databases have both complete schemas and no execution history.
// Preserve the old tables under distinct names. Any ambiguity must roll back
// the whole migration, including SQLite's rewrites of references on rename.
func retireEmptyRunflowDuplicates(tx *sql.Tx, pairs [][2]string) error {
	var tables int
	if err := tx.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type='table' AND name IN
 ('workflow_runs','workflow_node_runs','workflow_run_events','runflows','runflow_nodes','runflow_events')`).Scan(&tables); err != nil {
		return err
	}
	if tables != 2*len(pairs) {
		return nil
	}
	for _, pair := range pairs {
		for _, name := range pair {
			var populated bool
			if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM " + name + ")").Scan(&populated); err != nil {
				return err
			}
			if populated {
				return fmt.Errorf("conflicting runflow schemas: %s contains records", name)
			}
		}
	}
	// An older installer may have recreated all three old tables after a
	// successful migration. Allocate one fresh namespace for the entire group,
	// leaving previous generations, indexes and their internal references intact.
	prefix := "retired_empty_"
	for generation := 2; ; generation++ {
		var occupied bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema
 WHERE lower(name) IN (?,?,?))`, prefix+pairs[0][0], prefix+pairs[1][0], prefix+pairs[2][0]).Scan(&occupied); err != nil {
			return err
		}
		if !occupied {
			break
		}
		prefix = fmt.Sprintf("retired_empty_%d_", generation)
	}
	for _, pair := range pairs {
		if _, err := tx.Exec("ALTER TABLE " + pair[0] + " RENAME TO " + prefix + pair[0]); err != nil {
			return fmt.Errorf("preserve empty %s: %w", pair[0], err)
		}
	}
	var dependent bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema
 WHERE instr(lower(sql),?)>0
 AND NOT (type IN ('table','index') AND lower(tbl_name) IN (?,?,?)))`,
		prefix+"workflow_", prefix+pairs[0][0], prefix+pairs[1][0], prefix+pairs[2][0]).Scan(&dependent); err != nil {
		return err
	}
	if dependent {
		return fmt.Errorf("conflicting runflow schemas: legacy tables still referenced")
	}
	return nil
}
