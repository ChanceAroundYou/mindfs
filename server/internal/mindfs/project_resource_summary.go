package mindfs

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const projectResourcePageSize = 20
const projectResourceTaskBatchSize = 100

type projectResourceTask struct {
	TaskID             string `json:"task_id"`
	TaskNumber         int    `json:"task_number"`
	Name               string `json:"name,omitempty"`
	Status             string `json:"status"`
	Running            bool   `json:"running"`
	RunningWorkers     int    `json:"running_workers"`
	ConcurrencyState   string `json:"concurrency_state"`
	ActiveWorktrees    int    `json:"active_worktrees"`
	NeedsUserWorktrees int    `json:"needs_user_worktrees"`
	WorktreeState      string `json:"worktree_state"`
	ConflictCount      int    `json:"conflict_count"`
	InputTokens        *int   `json:"input_tokens"`
	OutputTokens       *int   `json:"output_tokens"`
	CachedTokens       *int   `json:"cached_tokens"`
	UsageState         string `json:"usage_state"`
	MeasuredRuns       int    `json:"measured_runs"`
	UnmeasuredRuns     int    `json:"unmeasured_runs"`
	WorkerCost         any    `json:"worker_cost"`
	CostState          string `json:"cost_state"`
}

// projectResourceSummary reads only task cards visible through the captured
// project main binding. Token totals include measured fold-ledger samples only;
// missing samples and unpriced worker cost remain explicitly unknown.
func projectResourceSummary(ctx context.Context, svc *Service, store *TaskStore, turn *ProjectContextTurn, taskID string, offset int) (map[string]any, error) {
	if svc == nil || store == nil || store.db == nil || turn == nil || turn.RootID == "" || turn.RootID != store.root.ID || turn.ContextKey != ProjectMainContextKey {
		return nil, ErrRouterReadCrossProject
	}
	if offset < 0 {
		return nil, errors.New("INVALID_OFFSET")
	}
	scope := projectDialogMainBinding(turn)
	tasks, err := projectResourceTasks(ctx, store, scope, taskID)
	if err != nil {
		return nil, err
	}
	if taskID != "" && len(tasks) == 0 {
		return map[string]any{"state": "not_found", "items": []projectResourceTask{}, "offset": offset}, nil
	}
	all := make([]projectResourceTask, 0, len(tasks))
	totals := map[string]int{
		"active_worktrees": 0, "legacy_bound_worktrees": 0, "needs_user_worktrees": 0,
		"conflicts": 0, "running_tasks": 0, "running_workers": 0,
		"measured_runs": 0, "unmeasured_runs": 0, "input_tokens": 0, "output_tokens": 0, "cached_tokens": 0,
		"tasks_with_worker_activity": 0, "tasks_with_measured_usage": 0, "tasks_with_unknown_usage": 0,
		"tasks_with_unknown_concurrency": 0, "tasks_with_unknown_worktrees": 0,
	}
	for _, task := range tasks {
		item, err := projectResourceTaskSummary(ctx, svc, store, task)
		if err != nil {
			return nil, err
		}
		all = append(all, item)
		totals["active_worktrees"] += item.ActiveWorktrees
		totals["needs_user_worktrees"] += item.NeedsUserWorktrees
		totals["conflicts"] += item.ConflictCount
		if item.WorktreeState == "legacy_bound" {
			totals["legacy_bound_worktrees"]++
		}
		if item.WorktreeState == "unknown" {
			totals["tasks_with_unknown_worktrees"]++
		}
		if item.Running {
			totals["running_tasks"]++
		}
		if item.ConcurrencyState == "unknown" {
			totals["tasks_with_unknown_concurrency"]++
		}
		totals["running_workers"] += item.RunningWorkers
		totals["measured_runs"] += item.MeasuredRuns
		totals["unmeasured_runs"] += item.UnmeasuredRuns
		if item.InputTokens != nil {
			totals["input_tokens"] += *item.InputTokens
		}
		if item.OutputTokens != nil {
			totals["output_tokens"] += *item.OutputTokens
		}
		if item.CachedTokens != nil {
			totals["cached_tokens"] += *item.CachedTokens
		}
		if item.MeasuredRuns > 0 {
			totals["tasks_with_measured_usage"]++
		}
		if item.UnmeasuredRuns > 0 || item.Running && item.MeasuredRuns == 0 {
			totals["tasks_with_unknown_usage"]++
		}
		if item.Running || item.MeasuredRuns > 0 || item.UnmeasuredRuns > 0 {
			totals["tasks_with_worker_activity"]++
		}
	}
	end := min(offset+projectResourcePageSize, len(all))
	items := []projectResourceTask{}
	if offset < len(all) {
		items = all[offset:end]
	}
	result := map[string]any{
		"state": "ok", "items": items, "offset": offset, "page_size": projectResourcePageSize,
		"summary": map[string]any{
			"task_count":  len(all),
			"worktrees":   map[string]any{"active": totals["active_worktrees"], "legacy_bound": totals["legacy_bound_worktrees"], "needs_user": totals["needs_user_worktrees"], "unknown_tasks": totals["tasks_with_unknown_worktrees"]},
			"concurrency": map[string]any{"running_tasks": totals["running_tasks"], "running_workers": totals["running_workers"], "unknown_tasks": totals["tasks_with_unknown_concurrency"]},
			"conflicts":   map[string]any{"worktrees_needing_user": totals["conflicts"]},
			"worker_usage": map[string]any{
				"source": "fold_usage_ledger", "state": projectResourceUsageState(totals["measured_runs"], totals["unmeasured_runs"]),
				"input_tokens": totals["input_tokens"], "output_tokens": totals["output_tokens"], "cached_tokens": totals["cached_tokens"],
				"measured_runs": totals["measured_runs"], "unmeasured_runs": totals["unmeasured_runs"],
				"tasks_with_worker_activity": totals["tasks_with_worker_activity"], "tasks_with_measured_usage": totals["tasks_with_measured_usage"], "tasks_with_unknown_usage": totals["tasks_with_unknown_usage"],
				"cost": nil, "cost_state": "not_reported", "cost_unknown_tasks": totals["tasks_with_worker_activity"],
			},
		},
		"as_of": time.Now().UTC(),
	}
	capacity, err := projectResourceCapacity(ctx, store, scope)
	if err != nil {
		return nil, err
	}
	result["project_capacity"] = capacity
	if end < len(all) {
		result["next_offset"] = end
	}
	return result, nil
}

func projectResourceCapacity(ctx context.Context, store *TaskStore, scope ProjectContext) (map[string]int, error) {
	if err := store.ensureDispatchSchema(ctx); err != nil {
		return nil, err
	}
	limit, err := projectExecLimitFor(ctx, store.db, scope.RootID, scope.ProjectID)
	if err != nil {
		return nil, err
	}
	used, err := projectExecOccupancy(ctx, store.db, scope.RootID, scope.ProjectID, "")
	if err != nil {
		return nil, err
	}
	var queued int
	err = store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_exec_queue q JOIN tasks t ON t.id=q.task_id AND t.root_id=q.root_id WHERE q.root_id=? AND q.project_id=? AND t.status='pending' AND t.archived_at=''`, scope.RootID, scope.ProjectID).Scan(&queued)
	if err != nil {
		return nil, err
	}
	return map[string]int{"limit": limit, "occupied": used, "available": max(0, limit-used), "queued": queued}, nil
}

// projectResourceOverview reads only capacity and current execution
// conflicts. Full history, token usage and per-task worktree detail stay on the
// explicit project_inspect(resources) path.
func projectResourceOverview(ctx context.Context, store *TaskStore, scope ProjectContext) (map[string]any, error) {
	capacity, err := projectResourceCapacity(ctx, store, scope)
	if err != nil {
		return nil, err
	}
	var runningTasks, runningWorkers, conflicts int
	err = store.db.QueryRowContext(ctx, visibleTasksCTE+`SELECT COUNT(*) FROM visible_tasks WHERE root_id=? AND archived_at='' AND status=?`, scopedTaskArgs(scope, []any{store.root.ID, StatusRunning})...).Scan(&runningTasks)
	if err != nil {
		return nil, err
	}
	err = store.db.QueryRowContext(ctx, visibleTasksCTE+`
SELECT COUNT(*) FROM visible_tasks t
JOIN task_execution_engines e ON e.task_id=t.id AND e.engine=?
JOIN runflows r ON r.id=e.runflow_id AND r.task_id=t.id
JOIN runflow_nodes n ON n.run_id=r.id AND n.status=?
WHERE t.root_id=? AND t.archived_at=''`, scopedTaskArgs(scope, []any{EngineWorkflow, RunflowNodeRunning, store.root.ID})...).Scan(&runningWorkers)
	if err != nil {
		return nil, err
	}
	var unknownTasks int
	err = store.db.QueryRowContext(ctx, visibleTasksCTE+`
SELECT COUNT(*) FROM visible_tasks t
WHERE t.root_id=? AND t.archived_at='' AND t.status=?
AND NOT EXISTS (
 SELECT 1 FROM task_execution_engines e
 JOIN runflows r ON r.id=e.runflow_id AND r.task_id=t.id
 WHERE e.task_id=t.id AND e.engine=?
)`, scopedTaskArgs(scope, []any{store.root.ID, StatusRunning, EngineWorkflow})...).Scan(&unknownTasks)
	if err != nil {
		return nil, err
	}
	err = store.db.QueryRowContext(ctx, visibleTasksCTE+`
SELECT COUNT(*) FROM visible_tasks t
JOIN task_worktrees w ON w.task_id=t.id
WHERE t.root_id=? AND t.archived_at='' AND w.state=?
AND (w.conflict_output<>'' OR json_valid(w.conflict_files_json) AND json_array_length(w.conflict_files_json)>0)`, scopedTaskArgs(scope, []any{store.root.ID, WorktreeStateNeedsUser})...).Scan(&conflicts)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"state": "ok", "project_capacity": capacity,
		"summary": map[string]any{
			"scope":       "project_visible_active_tasks",
			"concurrency": map[string]int{"running_tasks": runningTasks, "running_workers": runningWorkers, "unknown_tasks": unknownTasks},
			"conflicts":   map[string]int{"worktrees_needing_user": conflicts},
		},
		"detail": "project_inspect(view=resources) reads full usage and worktree detail",
	}, nil
}

func projectResourceTasks(ctx context.Context, store *TaskStore, scope ProjectContext, taskID string) ([]Task, error) {
	if taskID != "" {
		return store.ListTasks(ctx, ListTasksOptions{projectMain: &scope, TaskID: taskID, Limit: 1})
	}
	out := []Task{}
	for offset := 0; ; offset += projectResourceTaskBatchSize {
		batch, err := store.ListTasks(ctx, ListTasksOptions{projectMain: &scope, Limit: projectResourceTaskBatchSize, Offset: offset})
		if err != nil {
			return nil, err
		}
		out = append(out, batch...)
		if len(batch) < projectResourceTaskBatchSize {
			return out, nil
		}
	}
}

func projectResourceTaskSummary(ctx context.Context, svc *Service, store *TaskStore, task Task) (projectResourceTask, error) {
	item := projectResourceTask{TaskID: task.ID, TaskNumber: task.TaskNumber, Name: task.Name, Status: task.Status, Running: task.Status == StatusRunning, WorktreeState: "known", ConcurrencyState: "known", UsageState: "unknown", CostState: "not_reported"}
	item.Name, _ = redactRouterReadContent(item.Name)
	entries, err := store.ListWorktreeEntries(ctx, task.ID)
	if err != nil {
		item.WorktreeState = "unknown"
	} else {
		for _, entry := range entries {
			if entry.State == WorktreeStateActive {
				item.ActiveWorktrees++
			}
			if entry.State == WorktreeStateNeedsUser {
				item.NeedsUserWorktrees++
				if len(entry.ConflictFiles) > 0 || entry.ConflictOutput != "" {
					item.ConflictCount++
				}
			}
		}
		if len(entries) == 0 && task.WorktreePath != "" && task.WorktreeBuilt {
			item.WorktreeState = "legacy_bound"
		} else if len(entries) == 0 && task.CreateWorktree && task.WorktreeBuilt && task.WorktreePath == "" {
			item.WorktreeState = "unknown"
		}
	}
	runs, err := store.ListRunflowsForTask(ctx, task.ID)
	if err != nil {
		return item, fmt.Errorf("project resources: list runs for %s: %w", task.ID, err)
	}
	if task.ExecutionEngine == EngineWorkflow && task.RunflowID != "" {
		bound := false
		for _, run := range runs {
			if run.ID == task.RunflowID && run.TaskID == task.ID {
				bound = true
				break
			}
		}
		if !bound {
			item.ConcurrencyState = "unknown"
		} else {
			nodes, err := store.ListRunflowNodes(ctx, task.RunflowID)
			if err != nil {
				item.ConcurrencyState = "unknown"
			} else {
				for _, node := range nodes {
					if node.Status == RunflowNodeRunning {
						item.RunningWorkers++
					}
				}
			}
		}
	} else if task.Status == StatusRunning {
		// The task head confirms work is active, but there is no worker ledger row
		// to distinguish a direct session from an unbound worker.
		item.ConcurrencyState = "unknown"
	}
	if len(runs) == 0 {
		if item.Running {
			item.UsageState, item.CostState = "unknown", "unknown"
		} else {
			item.UsageState, item.CostState = "not_started", "not_applicable"
		}
		return item, nil
	}
	input, output, cached := 0, 0, 0
	for _, run := range runs {
		usage, ok := svc.completionUsage(ctx, task, run)
		if !ok {
			item.UnmeasuredRuns++
			continue
		}
		input += usage.Input
		output += usage.Output
		cached += usage.Cached
		item.MeasuredRuns++
	}
	if item.MeasuredRuns > 0 {
		item.InputTokens, item.OutputTokens, item.CachedTokens = &input, &output, &cached
	}
	item.UsageState = projectResourceUsageState(item.MeasuredRuns, item.UnmeasuredRuns)
	item.CostState = "not_reported"
	if item.MeasuredRuns == 0 {
		item.CostState = "unknown"
	}
	return item, nil
}

func projectResourceUsageState(measured, unmeasured int) string {
	switch {
	case measured == 0 && unmeasured == 0:
		return "unknown"
	case measured == 0:
		return "unknown"
	case unmeasured > 0:
		return "partial"
	default:
		return "measured"
	}
}
