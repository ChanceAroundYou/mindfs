package kanban

import (
	"context"
	"errors"
	"time"
)

// failWorkflowNodeBeforeStart persists a configuration/capability failure for
// a node that has not claimed a running turn. It uses the internal transition
// transaction so the NodeRun and event become visible together, and it never
// creates a session or marks the task as running.
func (s *Service) failWorkflowNodeBeforeStart(ctx context.Context, store *TaskStore, run *WorkflowRun, node WorkflowNode, nodeRun NodeRun, cause error) (NodeRun, error) {
	if cause == nil {
		cause = errors.New("workflow node cannot start")
	}
	nodeRun.Status = NodeRunFail
	nodeRun.FinishedAt = time.Now().UTC()
	nodeRun.Output = map[string]any{"error": cause.Error()}
	finished, won, err := store.CommitWorkflowNodeTransition(ctx, run, WorkflowNodeTransition{
		NodeRun:      nodeRun,
		EventType:    WorkflowEventNodeFailed,
		EventPayload: map[string]any{"status": NodeRunFail, "reason": cause.Error()},
	})
	if err != nil {
		return NodeRun{}, err
	}
	if !won {
		return finished, cause
	}
	if persistErr := s.persistWorkflowNodeProjectionAfterStartFailure(ctx, store, run, finished); persistErr != nil {
		return finished, persistErr
	}
	return finished, cause
}

func (s *Service) persistWorkflowNodeProjectionAfterStartFailure(ctx context.Context, store *TaskStore, run *WorkflowRun, nodeRun NodeRun) error {
	if nodeRun.LoopPath != "" {
		return nil
	}
	if err := s.saveWorkflowNodeProjection(ctx, store, run, nodeRun.NodeID, NodeRunFail, nodeRun.Output); err != nil {
		return err
	}
	return s.projectWorkflowTaskStatus(ctx, store, run)
}
