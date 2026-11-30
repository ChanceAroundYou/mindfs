package kanban

import "context"

// attachTaskExecutionEngines exposes the existing engine binding to task-card
// consumers without duplicating the lookup in the browser.
func (s *TaskStore) attachTaskExecutionEngines(ctx context.Context, tasks []Task) {
	for i := range tasks {
		engine, err := taskEngineOf(ctx, s.db, tasks[i].ID)
		if err != nil {
			continue
		}
		tasks[i].ExecutionEngine = engine.Engine
		tasks[i].WorkflowRunID = engine.WorkflowRunID
		if engine.Engine != EngineWorkflow {
			continue
		}
		tasks[i].WorkflowRetryable = workflowTaskRetryable(ctx, s, tasks[i].ID)
	}
}
