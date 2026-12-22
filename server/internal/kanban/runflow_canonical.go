package kanban

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
)

// Keep the graph, revision and node facts in one SQLite read snapshot.
const topLevelFacts = ` FROM runflow_nodes WHERE run_id=runflows.id AND loop_path='' AND iteration=0`
const nodeStatusColumn = `(SELECT json_group_object(node_id,status)` + topLevelFacts + `)`
const nodeFactColumns = nodeStatusColumn + `,(SELECT json_group_object(node_id,json(output_json))` + topLevelFacts + ` AND output_json NOT IN ('{}','null',''))`

// Only apply intentional DTO changes. Worker transitions have their own CAS and
// must survive a stale graph save, even when the graph revision did not change.
func saveNodeFacts(ctx context.Context, tx *sql.Tx, r *Runflow, stamp string) error {
	for id, status := range r.NodeStates {
		if status == "" {
			continue
		}
		output := r.NodeOutputs[id]
		before := r.loadedStates[id]
		if before == status && reflect.DeepEqual(output, r.loadedOutputs[id]) {
			continue
		}
		if before == "" && status == RunflowNodePending && len(output) == 0 {
			continue
		}
		data, err := marshalWorkflowJSON(output)
		if err != nil {
			return err
		}
		if output == nil {
			data = "{}"
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO runflow_nodes(id,run_id,node_id,status,output_json,created_at,updated_at) VALUES(?,?,?,?,?,?,?)
   ON CONFLICT(run_id,node_id,loop_path,iteration) DO UPDATE SET status=excluded.status,output_json=CASE WHEN runflow_nodes.status=excluded.status AND excluded.output_json='{}' THEN runflow_nodes.output_json ELSE excluded.output_json END,updated_at=excluded.updated_at
   WHERE runflow_nodes.status=? OR runflow_nodes.status=excluded.status AND (runflow_nodes.output_json=excluded.output_json OR excluded.output_json='{}')`, newID("node"), r.ID, id, status, data, stamp, stamp, before)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("node %s: %w", id, ErrRunConflict)
		}
	}
	r.snapshotFacts()
	return nil
}

func (r *Runflow) snapshotFacts() {
	r.loadedStates = cloneWorkflowStringMap(r.NodeStates)
	r.loadedOutputs = cloneWorkflowOutputMap(r.NodeOutputs)
}
