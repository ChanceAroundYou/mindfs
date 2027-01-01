package mindfs

import (
	"context"
	"encoding/json"
)

// attachTaskExecutionEngines exposes the existing engine binding to task-card
// consumers without duplicating the lookup in the browser.
func (s *TaskStore) attachTaskExecutionEngines(ctx context.Context, tasks []Task) {
	s.attachProjectManagement(ctx, tasks)
	for i := range tasks {
		engine, err := taskEngineOf(ctx, s.db, tasks[i].ID)
		if err != nil {
			continue
		}
		tasks[i].ExecutionEngine = engine.Engine
		tasks[i].RunflowID = engine.RunflowID
		if engine.Engine != EngineWorkflow {
			continue
		}
		tasks[i].WorkflowRetryable = workflowTaskRetryable(ctx, s, tasks[i].ID)
	}
}

// A frozen task keeps its owner. Read only the persisted ownership for this
// page, independent of short-lived action permissions and control snapshots.
func (s *TaskStore) attachProjectManagement(ctx context.Context, tasks []Task) {
	if len(tasks) == 0 {
		return
	}
	ids := make([]string, len(tasks))
	for i := range tasks {
		ids[i] = tasks[i].ID
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return
	}
	rows, err := s.db.QueryContext(ctx, `SELECT task_id,project_id FROM project_task_routes
 WHERE root_id=? AND owner_side='project' AND task_id IN (SELECT value FROM json_each(?))`, s.root.ID, string(raw))
	if err != nil {
		return
	} // Older roots may not have initialized the optional cutover tables.
	defer rows.Close()
	managed := make(map[string]string)
	for rows.Next() {
		var id, project string
		if rows.Scan(&id, &project) != nil {
			return
		}
		managed[id] = project
	}
	if rows.Err() != nil {
		return
	}
	for i := range tasks {
		if tasks[i].RootID == s.root.ID {
			tasks[i].ProjectID = managed[tasks[i].ID]
		}
		tasks[i].ProjectManaged = tasks[i].RootID == s.root.ID && tasks[i].ProjectID != ""
	}
}

// Project list tools only need the binding to compare with the progress
// snapshot. The board's retry hints would load every task's full run history.
func (s *TaskStore) attachProjectPageEngines(ctx context.Context, tasks []Task) error {
	if len(tasks) == 0 {
		return nil
	}
	ids := make([]string, len(tasks))
	for i := range tasks {
		ids[i] = tasks[i].ID
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT p.key, e.engine, e.runflow_id FROM json_each(?) p
 JOIN task_execution_engines e ON e.task_id=p.value`, string(raw))
	if err != nil {
		return err
	}
	defer rows.Close()
	for i := range tasks {
		tasks[i].ExecutionEngine = EngineConversation
	}
	for rows.Next() {
		var i int
		var engine, runID string
		if err := rows.Scan(&i, &engine, &runID); err != nil {
			return err
		}
		if engine != "legacy" {
			tasks[i].ExecutionEngine = engine
		}
		tasks[i].RunflowID = runID
	}
	return rows.Err()
}
