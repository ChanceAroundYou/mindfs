package kanban

import (
	"context"
	"errors"
	"fmt"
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
	if applied, err := s.saveWorkflowNodeProjection(ctx, store, run, nodeRun, NodeRunFail, nodeRun.Output); err != nil || !applied {
		return err
	}
	return s.projectWorkflowTaskStatus(ctx, store, run)
}

// Recheck ownership on every revision conflict. A retry advances both the
// execution generation and graph revision in one transaction.
func (s *Service) saveWorkflowNodeProjection(ctx context.Context, store *TaskStore, run *WorkflowRun, node NodeRun, status string, output map[string]any) (bool, error) {
	nodeID := node.NodeID
	const attempts = 5
	for i := 0; i < attempts; i++ {
		current, err := store.WorkflowNodeRunByID(ctx, node.ID)
		if err != nil {
			return false, err
		}
		if current.ExecutionGen != node.ExecutionGen || current.BindingVersion != node.BindingVersion || current.Status != status {
			return false, nil
		}
		if run.NodeStates == nil {
			run.NodeStates = map[string]string{}
		}
		if run.NodeOutputs == nil {
			run.NodeOutputs = map[string]map[string]any{}
		}
		run.NodeStates[nodeID] = status
		run.NodeOutputs[nodeID] = output
		err = store.SaveWorkflowRun(ctx, run)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, ErrRunConflict) {
			return false, err
		}
		fresh, loadErr := store.WorkflowRunByID(ctx, run.ID)
		if loadErr != nil {
			return false, loadErr
		}
		*run = *fresh
	}
	return false, fmt.Errorf("%w: node %s projection lost %d revision races", ErrRunConflict, nodeID, attempts)
}
