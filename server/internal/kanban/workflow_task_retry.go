package kanban

import (
	"context"
	"errors"
	"fmt"
)

// RetryWorkflowTask is the task-card continuation entry point. It selects the
// latest actionable top-level node and delegates to the node retry method, so
// card and node-level retry share the same evidence and concurrency guards.
func (s *Service) RetryWorkflowTask(ctx context.Context, rootID, taskID, reason string) (TaskDetail, error) {
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return TaskDetail{}, err
	}
	if task.Status != StatusPending && task.Status != StatusFail && task.Status != StatusWaitingUser {
		return TaskDetail{}, fmt.Errorf("workflow task is not failed: %s", task.Status)
	}
	runs, err := store.ListWorkflowRunsForTask(ctx, task.ID)
	if err != nil {
		return TaskDetail{}, err
	}
	if len(runs) == 0 {
		return TaskDetail{}, fmt.Errorf("%w: task has no workflow run", ErrWorkflowNodeRunNotActionable)
	}
	rows, err := store.ListWorkflowNodeRuns(ctx, runs[0].ID)
	if err != nil {
		return TaskDetail{}, err
	}
	latest := map[string]NodeRun{}
	for _, row := range rows {
		if row.LoopPath != "" {
			continue
		}
		if old, ok := latest[row.NodeID]; !ok || row.Attempt > old.Attempt {
			latest[row.NodeID] = row
		}
	}
	for _, row := range latest {
		switch row.Status {
		case NodeRunFail, NodeRunUnknown, NodeRunWaitingUser:
			if _, err := s.CreateWorkflowNodeAttempt(ctx, rootID, task.ID, row.ID, reason); err != nil {
				return TaskDetail{}, err
			}
			return store.GetDetail(ctx, task.ID)
		}
	}
	return TaskDetail{}, errors.New("workflow task has no actionable failed node")
}

func workflowTaskRetryable(ctx context.Context, store *TaskStore, taskID string) bool {
	runs, err := store.ListWorkflowRunsForTask(ctx, taskID)
	if err != nil || len(runs) == 0 {
		return false
	}
	rows, err := store.ListWorkflowNodeRuns(ctx, runs[0].ID)
	if err != nil {
		return false
	}
	latest := map[string]NodeRun{}
	for _, row := range rows {
		if row.LoopPath == "" {
			if old, ok := latest[row.NodeID]; !ok || row.Attempt > old.Attempt {
				latest[row.NodeID] = row
			}
		}
	}
	for _, row := range latest {
		if row.Status == NodeRunFail || row.Status == NodeRunUnknown {
			return true
		}
	}
	return false
}
