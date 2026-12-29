package kanban

import (
	"context"
	"encoding/json"
)

// projectTaskExecutionSummaries takes bounded batch snapshots. The execution
// engine binding, rather than a task projection field, identifies the current Run.
func projectTaskExecutionSummaries(ctx context.Context, store *TaskStore, tasks []Task) map[string]map[string]any {
	if store == nil || len(tasks) == 0 {
		return map[string]map[string]any{}
	}
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.ID)
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil
	}
	rows, err := store.db.QueryContext(ctx, `SELECT t.id,COALESCE(e.engine,''),COALESCE(e.runflow_id,''),COALESCE(r.id,''),COALESCE(r.task_id,'')
 FROM tasks t LEFT JOIN task_execution_engines e ON e.task_id=t.id LEFT JOIN runflows r ON r.id=e.runflow_id
 WHERE t.root_id=? AND t.id IN (SELECT value FROM json_each(?))`, store.root.ID, string(raw))
	if err != nil {
		return nil
	}
	type binding struct{ engine, runID, foundRunTask string }
	bindings := map[string]binding{}
	var runIDs []string
	for rows.Next() {
		var id, engine, runID, runRowID, runTask string
		if rows.Scan(&id, &engine, &runID, &runRowID, &runTask) != nil {
			rows.Close()
			return nil
		}
		b := binding{engine: engine, runID: runID}
		if runRowID != "" {
			b.foundRunTask = runTask
			runIDs = append(runIDs, runRowID)
		}
		bindings[id] = b
	}
	if rows.Err() != nil {
		rows.Close()
		return nil
	}
	rows.Close()
	nodes := map[string][8]int{}
	if len(runIDs) > 0 {
		rawRuns, _ := json.Marshal(runIDs)
		nodeRows, queryErr := store.db.QueryContext(ctx, `SELECT run_id,COUNT(*),SUM(status='running'),SUM(status='pending'),
 SUM(status='pending' AND pending_reason IN ('awaiting_approval','awaiting_answer','awaiting_user')),
 SUM(status='pending' AND pending_reason='recovery_required'),SUM(status='success'),SUM(status='skipped'),SUM(status='fail'),SUM(status='cancelled') FROM runflow_nodes
 WHERE run_id IN (SELECT value FROM json_each(?)) GROUP BY run_id`, string(rawRuns))
		if queryErr != nil {
			return nil
		}
		for nodeRows.Next() {
			var runID string
			var total, running, pending, waiting, recovery, success, skipped, failed, cancelled int
			if nodeRows.Scan(&runID, &total, &running, &pending, &waiting, &recovery, &success, &skipped, &failed, &cancelled) != nil {
				nodeRows.Close()
				return nil
			}
			nodes[runID] = [8]int{total, running, pending, waiting, recovery, success + skipped, failed, cancelled}
		}
		if nodeRows.Err() != nil {
			nodeRows.Close()
			return nil
		}
		nodeRows.Close()
	}
	out := make(map[string]map[string]any, len(tasks))
	for _, task := range tasks {
		b, ok := bindings[task.ID]
		if !ok {
			continue
		}
		if b.engine == "" && task.RunflowID == "" || b.engine != EngineWorkflow && b.runID == "" && task.RunflowID == "" {
			out[task.ID] = map[string]any{"run_state": "no_current_run"}
			continue
		}
		if b.engine != EngineWorkflow || b.runID == "" || b.foundRunTask == "" {
			out[task.ID] = map[string]any{"run_state": "conflict", "next_step": "reconcile task and execution Run bindings"}
			continue
		}
		if b.foundRunTask != task.ID || task.RunflowID != "" && task.RunflowID != b.runID {
			out[task.ID] = map[string]any{"run_state": "conflict", "run_id": b.runID, "next_step": "reconcile task and execution Run bindings"}
			continue
		}
		counts, exists := nodes[b.runID]
		if !exists || counts[0] == 0 {
			out[task.ID] = map[string]any{"run_state": "unknown", "run_id": b.runID, "next_step": "inspect current Run node records"}
			continue
		}
		state, next := "pending", "inspect pending Run nodes"
		switch {
		case counts[6] > 0:
			state, next = "blocked", "inspect failed current Run nodes"
		case counts[4] > 0:
			state, next = "recovery_required", "inspect current Run recovery requirements"
		case counts[7] > 0:
			state = "cancelled"
		case counts[1] > 0:
			state, next = "running", "wait for current Run nodes and verify their receipts"
		case counts[3] > 0:
			state, next = "waiting", "resolve the current Run node waiting condition"
		case counts[2] > 0:
			state, next = "pending", "inspect queued current Run nodes"
		case counts[5] == counts[0] && (task.Status == StatusSuccess || task.ArchivedAt != ""):
			state, next = "task_finished", ""
		case counts[5] == counts[0]:
			state, next = "success_pending_acceptance", "verify delivery and acceptance evidence"
		}
		if task.Status == StatusCancelled {
			state, next = "cancelled", ""
		} else if task.Status == StatusSuccess && state != "task_finished" {
			state, next = "conflict", "reconcile successful task status with current Run nodes"
		}
		out[task.ID] = map[string]any{"run_state": "current", "run_id": b.runID, "execution_state": state, "nodes": map[string]int{"total": counts[0], "running": counts[1], "pending": counts[2], "waiting": counts[3], "recovery_required": counts[4], "settled": counts[5], "failed": counts[6], "cancelled": counts[7]}, "next_step": next}
	}
	return out
}

func projectTaskPriorReviewRuns(ctx context.Context, store *TaskStore, tasks []Task, available bool) map[string]string {
	if !available || store == nil || len(tasks) == 0 {
		return map[string]string{}
	}
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.ID)
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil
	}
	rows, err := store.db.QueryContext(ctx, `SELECT r.task_id,r.run_id FROM project_delivery_reviews r JOIN (
 SELECT task_id,MAX(rowid) latest FROM project_delivery_reviews WHERE task_id IN (SELECT value FROM json_each(?)) GROUP BY task_id
) latest ON r.rowid=latest.latest`, string(raw))
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var id, run string
		if rows.Scan(&id, &run) != nil {
			return nil
		}
		out[id] = run
	}
	if rows.Err() != nil {
		return nil
	}
	return out
}
