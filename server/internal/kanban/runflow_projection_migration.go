package kanban

import (
	"database/sql"
	"encoding/json"
	"fmt"
)

// Backfill only top-level facts. A real attempt owns its status, binding and
// output; the legacy cancellation fence must still prevent future delivery.
func (s *TaskStore) migrateRunflowProjections() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRow(`SELECT count(*) FROM pragma_table_info('runflows') WHERE name IN ('node_states_json','node_outputs_json')`).Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		return nil
	}
	if count != 2 {
		return fmt.Errorf("incomplete legacy runflow projection schema")
	}
	rows, err := tx.Query(`SELECT id,node_states_json,node_outputs_json,created_at,updated_at FROM runflows`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, states, outputs, created, updated string
		if err := rows.Scan(&id, &states, &outputs, &created, &updated); err != nil {
			return err
		}
		if err := backfillRunflowFacts(tx, id, states, outputs, created, updated); err != nil {
			return fmt.Errorf("migrate runflow %s: %w", id, err)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := tx.Exec(`ALTER TABLE runflows DROP COLUMN node_states_json; ALTER TABLE runflows DROP COLUMN node_outputs_json`); err != nil {
		return err
	}
	return tx.Commit()
}

func backfillRunflowFacts(tx *sql.Tx, id, rawStates, rawOutputs, created, updated string) error {
	var states map[string]string
	var outputs map[string]json.RawMessage
	if err := json.Unmarshal([]byte(rawStates), &states); err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(rawOutputs), &outputs); err != nil {
		return err
	}
	if states == nil {
		states = map[string]string{}
	}
	for k := range outputs {
		if states[k] == "" {
			states[k] = RunflowNodePending
		}
	}
	for k, status := range states {
		if k == "" {
			return fmt.Errorf("empty node id")
		}
		if status == "" {
			status = RunflowNodePending
		}
		if !workflowNodeStatusValid(status) && status != "queued" && status != "waiting_user" && status != "unknown" {
			return fmt.Errorf("invalid legacy status for %s", k)
		}
		output := string(outputs[k])
		if output == "" || output == "null" {
			output = "{}"
		}
		if output[0] != '{' {
			return fmt.Errorf("invalid output for %s", k)
		}
		_, err := tx.Exec(`INSERT INTO runflow_nodes(id,run_id,node_id,status,output_json,created_at,updated_at) VALUES(?,?,?,?,?,?,?)
 ON CONFLICT(run_id,node_id,loop_path,iteration) DO UPDATE SET
 status=CASE WHEN excluded.status='cancelled' AND runflow_nodes.status IN ('pending','queued','waiting_user','unknown') THEN 'cancelled' ELSE runflow_nodes.status END,
 output_json=CASE WHEN runflow_nodes.output_json IN ('','null','{}') AND runflow_nodes.status=excluded.status THEN excluded.output_json ELSE runflow_nodes.output_json END`, newID("node"), id, k, status, output, created, updated)
		if err != nil {
			return err
		}
	}
	return nil
}
