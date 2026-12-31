package mindfs

import (
	"context"
	"encoding/json"
)

// Aggregate only nodes on the engine's current, task-owned Run. A missing
// binding and an unreadable snapshot must never look like completed work.
func projectTaskExecutionSummaries(ctx context.Context, store *TaskStore, tasks []Task, user string) map[string]map[string]any {
	if store == nil || len(tasks) == 0 {
		return nil
	}
	ids := make([]string, 0, len(tasks))
	cards := make(map[string]Task, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.ID)
		cards[task.ID] = task
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil
	}
	rows, err := store.db.QueryContext(ctx, `SELECT t.id,t.status,COALESCE(e.engine,''),COALESCE(e.runflow_id,''),COALESCE(r.id,''),
 COALESCE(r.revision,0), COUNT(n.id), COUNT(*) FILTER (WHERE n.status='running'), COUNT(*) FILTER (WHERE n.status='pending'),
 COUNT(*) FILTER (WHERE n.status='pending' AND n.pending_reason IN ('awaiting_approval','awaiting_answer','awaiting_user')),
 COUNT(*) FILTER (WHERE n.status='pending' AND n.pending_reason='recovery_required'),
 COUNT(*) FILTER (WHERE n.status='success'), COUNT(*) FILTER (WHERE n.status='skipped'),
 COUNT(*) FILTER (WHERE n.status='pending' AND n.pending_reason='' AND json_valid(n.output_json) AND json_extract(n.output_json,'$.outcome') IN ('blocked','silent')),
 COUNT(*) FILTER (WHERE n.status='fail'), COUNT(*) FILTER (WHERE n.status='cancelled'),
 EXISTS(SELECT 1 FROM runflows older JOIN runflow_nodes busy ON busy.run_id=older.id
 WHERE older.task_id=t.id AND older.id<>COALESCE(r.id,'') AND busy.status='running'),
 EXISTS(SELECT 1 FROM pending_asks a WHERE a.task_id=t.id AND a.root_id=t.root_id AND a.user_id=? AND a.user_id!='' AND a.kind='approval' AND a.action_kind LIKE 'project.%' AND a.status IN ('pending','approved','executing','execution_unknown'))
 FROM tasks t LEFT JOIN task_execution_engines e ON e.task_id=t.id
 LEFT JOIN runflows r ON r.id=e.runflow_id AND r.task_id=t.id
 LEFT JOIN runflow_nodes n ON n.run_id=r.id
 WHERE t.root_id=? AND t.id IN (SELECT value FROM json_each(?)) GROUP BY t.id`, user, store.root.ID, string(raw))
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := make(map[string]map[string]any, len(tasks))
	for rows.Next() {
		var id, status, engine, bound, run string
		var revision, total, running, pending, waiting, recovery, success, skipped, parked, failed, cancelled int
		var pendingAction, priorActive bool
		if rows.Scan(&id, &status, &engine, &bound, &run, &revision, &total, &running, &pending, &waiting, &recovery, &success, &skipped, &parked, &failed, &cancelled, &priorActive, &pendingAction) != nil {
			return nil
		}
		task := cards[id]
		row := map[string]any{}
		out[id] = row
		if priorActive {
			row["prior_run_active"] = true
		}
		if pendingAction {
			row["pending_action"] = true
		}
		if task.Status != status || task.RunflowID != bound || (engine == EngineWorkflow && (run == "" || !projectHintID(run))) || (engine != EngineWorkflow && bound != "") {
			row["run_state"], row["next_step"] = "conflict", "reconcile task and execution Run bindings"
			continue
		}
		if run == "" {
			row["run_state"] = "no_current_run"
			switch status {
			case StatusSuccess:
				row["execution_state"] = "task_finished"
			case StatusCancelled:
				row["execution_state"] = "cancelled"
			default:
				row["next_step"] = "inspect the direct exchange or launch state"
			}
			continue
		}
		row["run_id"], row["revision"] = run, revision
		if total == 0 {
			row["run_state"], row["next_step"] = "unknown", "inspect current Run node records"
			continue
		}
		state, next := "unknown", "inspect current Run node records"
		switch {
		case running > 0:
			state, next = "running", "wait for current Run nodes and verify their receipts"
		case waiting > 0:
			state, next = "waiting", "resolve the current Run node waiting condition"
		case failed > 0:
			state, next = "blocked", "inspect failed current Run nodes"
		case recovery > 0:
			state, next = "recovery_required", "inspect current Run recovery requirements"
		case cancelled > 0:
			state, next = "cancelled", "inspect cancelled current Run nodes"
		case parked > 0:
			state, next = "blocked", "inspect the parked node result before deciding whether to continue"
		case pending > 0:
			state, next = "pending", "inspect queued current Run nodes"
		case success+skipped == total && status == StatusSuccess:
			state, next = "task_finished", ""
		case success > 0 && success+skipped == total:
			state, next = "success_pending_acceptance", "verify delivery and acceptance evidence"
		}
		if status == StatusCancelled {
			state, next = "cancelled", ""
		} else if status == StatusSuccess && state != "task_finished" {
			state, next = "conflict", "reconcile successful task status with current Run nodes"
		}
		row["run_state"], row["execution_state"], row["next_step"] = "current", state, next
		row["nodes"] = map[string]int{"total": total, "running": running, "pending": pending, "waiting": waiting, "parked": parked, "recovery_required": recovery, "settled": success + skipped, "failed": failed, "cancelled": cancelled}
	}
	if rows.Err() != nil {
		return nil
	}
	return out
}

func projectTaskPriorReviewRuns(ctx context.Context, store *TaskStore, tasks []Task, available bool) map[string]bool {
	if !available || store == nil || len(tasks) == 0 {
		return nil
	}
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.ID)
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil
	}
	rows, err := store.db.QueryContext(ctx, `SELECT DISTINCT r.task_id FROM project_delivery_reviews r
 JOIN tasks t ON t.id=r.task_id WHERE t.root_id=? AND t.id IN (SELECT value FROM json_each(?))`, store.root.ID, string(raw))
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var id string
		if rows.Scan(&id) != nil {
			return nil
		}
		out[id] = true
	}
	if rows.Err() != nil {
		return nil
	}
	return out
}
