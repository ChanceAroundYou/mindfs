package mindfs

import (
	"context"
	"encoding/json"
	"errors"
)

// projectOverviewRead keeps project facts in one bounded batch. Each task's
// execution identity is recorded on the turn so later implicit actions can
// detect replacement runs.
func projectOverviewRead(ctx context.Context, turn *ProjectContextTurn, store *TaskStore, after, snapshot int, out map[string]any) (string, error) {
	if after < 0 || snapshot < 0 || after > snapshot {
		return "", errors.New("INVALID_CURSOR")
	}
	binding := projectDialogMainBinding(turn)
	var highWater, hasAfter, hasSnapshot int
	if err := store.db.QueryRowContext(ctx, visibleTasksCTE+`SELECT COALESCE(MAX(task_number),0), COALESCE(MAX(task_number=?),0), COALESCE(MAX(task_number=?),0) FROM visible_tasks WHERE root_id=?`, scopedTaskArgs(binding, []any{after, snapshot, store.root.ID})...).Scan(&highWater, &hasAfter, &hasSnapshot); err != nil {
		return "", errors.New("PROJECT_TASKS_UNAVAILABLE")
	}
	if after > 0 && hasAfter == 0 || snapshot > 0 && hasSnapshot == 0 {
		return "", errors.New("INVALID_CURSOR")
	}
	plan, err := store.ProjectPlan(ctx, binding)
	if err != nil {
		return "", errors.New("PROJECT_PLAN_UNAVAILABLE")
	}
	plan.Goal, _ = redactRouterReadContent(plan.Goal)
	plan.Stage, _ = redactRouterReadContent(plan.Stage)
	plan.Roadmap, _ = redactRouterReadContent(plan.Roadmap)
	for i := range plan.Goals {
		plan.Goals[i].Status, _ = redactRouterReadContent(plan.Goals[i].Status)
		plan.Goals[i].Title, _ = redactRouterReadContent(plan.Goals[i].Title)
	}
	for i := range plan.Stages {
		plan.Stages[i].Status, _ = redactRouterReadContent(plan.Stages[i].Status)
		plan.Stages[i].Title, _ = redactRouterReadContent(plan.Stages[i].Title)
	}
	if snapshot == 0 {
		snapshot = highWater
	}
	tasks, err := projectOverviewTaskPage(ctx, store, binding, after, snapshot)
	if err != nil {
		return "", errors.New("PROJECT_TASKS_UNAVAILABLE")
	}
	progress := projectTaskExecutionSummaries(ctx, store, tasks, turn.holder.service.ApprovalUser())
	if len(tasks) > 0 && progress == nil {
		return "", errors.New("PROJECT_EXECUTION_UNAVAILABLE")
	}
	truncated := len(tasks) > 20
	if truncated {
		tasks = tasks[:20]
	}
	plans, planErr := projectPagePlans(ctx, store, binding, tasks, false)
	items := make([]map[string]any, 0, len(tasks))
	for _, task := range tasks {
		name, _ := redactRouterReadContent(task.Name)
		result, _ := redactRouterReadContent(task.ResultSummary)
		failure, _ := redactRouterReadContent(task.LastError)
		item := map[string]any{"task_id": task.ID, "number": task.TaskNumber, "title": name, "status": task.Status, "result_summary": result, "last_error": failure, "started_at": task.StartedAt}
		if summary, ok := progress[task.ID]; ok {
			item["execution"] = summary
			turn.observeProjectRun(task.ID, summary)
		} else {
			item["execution_state"] = "unknown"
		}
		planning := plans[task.ID]
		if planErr != nil {
			item["planning"] = map[string]any{"state": "unavailable"}
		} else if len(planning) == 0 {
			item["planning"] = map[string]any{"state": "none"}
		} else {
			item["planning"] = planning
		}
		items = append(items, item)
	}
	// Project-wide queries appear on the first page only; later task pages say
	// explicitly that global data was not reread.
	global := map[string]any{"state": "not_read_on_this_page"}
	if after == 0 {
		questions := map[string]any{}
		if err := projectPendingWorkerQuestions(ctx, turn, store, "", turn.holder.service.ApprovalUser(), 0, questions); err != nil {
			questions = map[string]any{"state": "unavailable"}
		}
		approvals, approvalErr := projectOverviewPendingApprovals(ctx, store, binding, turn.holder.service.ApprovalUser())
		if approvalErr != nil {
			approvals = map[string]any{"state": "unavailable"}
		}
		resources, err := projectResourceOverview(ctx, store, binding)
		if err != nil {
			resources = map[string]any{"state": "unavailable"}
		}
		global = map[string]any{"state": "read", "worker_questions": questions, "approvals": approvals, "resources": resources}
	}
	out["plan"] = plan
	out["tasks"] = items
	out["tasks_truncated"] = truncated
	if truncated {
		out["after_task_number"] = tasks[len(tasks)-1].TaskNumber
	}
	out["snapshot_task_number"] = snapshot
	out["global"] = global
	out["scope"] = "project_main_binding"
	return marshalRouterToolJSON(out)
}

func projectOverviewTaskPage(ctx context.Context, store *TaskStore, binding ProjectContext, after, snapshot int) ([]Task, error) {
	args := scopedTaskArgs(binding, []any{store.root.ID, after, snapshot, 21})
	rows, err := store.db.QueryContext(ctx, visibleTasksCTE+`SELECT `+taskSelectColumns+` FROM visible_tasks WHERE root_id=? AND archived_at='' AND task_number>? AND task_number<=? ORDER BY task_number ASC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	items := []Task{}
	for rows.Next() {
		item, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return items, store.attachProjectPageEngines(ctx, items)
}

func projectOverviewPendingApprovals(ctx context.Context, store *TaskStore, binding ProjectContext, user string) (map[string]any, error) {
	if user == "" {
		return nil, errors.New("approval account unavailable")
	}
	rows, err := store.db.QueryContext(ctx, visibleTasksCTE+`SELECT a.id,a.task_id,a.action_kind,a.status,a.created_at FROM pending_asks a JOIN visible_tasks t ON t.id=a.task_id AND t.root_id=a.root_id WHERE t.root_id=? AND a.user_id=? AND a.kind='approval' AND a.status IN ('pending','approved','executing','execution_unknown') ORDER BY a.created_at,a.id LIMIT 21`, scopedTaskArgs(binding, []any{store.root.ID, user})...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]map[string]any, 0, 20)
	truncated := false
	for rows.Next() {
		var id, task, kind, status, created string
		if err := rows.Scan(&id, &task, &kind, &status, &created); err != nil {
			return nil, err
		}
		if len(items) == 20 {
			truncated = true
			break
		}
		items = append(items, map[string]any{"approval_id": id, "task_id": task, "kind": kind, "status": status, "created_at": created})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	result := map[string]any{"items": items, "truncated": truncated}
	if truncated {
		result["full_history_from_start"] = "project_inspect(view=approvals,offset=0)"
	}
	return result, nil
}

// Read only this page. A dependency outside the current binding is a blocker
// without disclosing its ID, title or execution status.
func projectPagePlans(ctx context.Context, store *TaskStore, binding ProjectContext, tasks []Task, withAcceptance bool) (map[string]map[string]any, error) {
	present, err := projectTaskEditTablePresent(ctx, store.db)
	if err != nil {
		return nil, err
	}
	if !present {
		result := make(map[string]map[string]any, len(tasks))
		for _, task := range tasks {
			result[task.ID] = map[string]any{"state": "not_initialized"}
		}
		return result, nil
	}
	if len(tasks) == 0 {
		return map[string]map[string]any{}, nil
	}
	ids := make([]string, 0, len(tasks))
	for _, t := range tasks {
		ids = append(ids, t.ID)
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := store.db.QueryContext(ctx, visibleTasksCTE+`
 SELECT p.task_id,p.goal,CASE WHEN ? THEN p.acceptance_json ELSE '[]' END,p.priority,p.revision,
 CASE WHEN json_valid(p.depends_on_json) THEN json_type(p.depends_on_json)='array' ELSE 0 END,
 dep.key IS NOT NULL,COALESCE(dep.type,''),COALESCE(d.id,''),COALESCE(d.status,'')
 FROM project_task_edit_state p JOIN visible_tasks v ON v.id=p.task_id AND v.root_id=p.root_id
 LEFT JOIN json_each(CASE WHEN json_valid(p.depends_on_json) THEN p.depends_on_json ELSE '[]' END) dep
 LEFT JOIN visible_tasks d ON d.id=dep.value AND d.root_id=p.root_id
 WHERE p.root_id=? AND p.task_id IN (SELECT value FROM json_each(?)) AND p.revision>0
 ORDER BY p.task_id,dep.key`, scopedTaskArgs(binding, []any{withAcceptance, store.root.ID, string(raw)})...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]map[string]any{}
	for rows.Next() {
		var id, goal, acceptance, dep, status string
		var priority, rev int
		var has, valid bool
		var kind string
		if err := rows.Scan(&id, &goal, &acceptance, &priority, &rev, &valid, &has, &kind, &dep, &status); err != nil {
			return nil, err
		}
		if !valid || (has && kind != "text") {
			result[id] = map[string]any{"state": "unavailable"}
			continue
		}
		row := result[id]
		if row == nil {
			goal, _ = redactRouterReadContent(goal)
			row = map[string]any{"goal": goal, "priority": priority, "revision": rev, "depends_on": []string{}, "blocked": false}
			if withAcceptance {
				var items []string
				if err := json.Unmarshal([]byte(acceptance), &items); err != nil {
					result[id] = map[string]any{"state": "unavailable"}
					continue
				}
				if items == nil {
					items = []string{}
				}
				for i := range items {
					items[i], _ = redactRouterReadContent(items[i])
				}
				row["acceptance"] = items
			}
			result[id] = row
		}
		if !has || row["state"] == "unavailable" {
			continue
		}
		if dep == "" {
			row["dependency_state"] = "unavailable"
		} else {
			row["depends_on"] = append(row["depends_on"].([]string), dep)
		}
		if status != string(StatusSuccess) {
			row["blocked"] = true
		}
	}
	return result, rows.Err()
}
