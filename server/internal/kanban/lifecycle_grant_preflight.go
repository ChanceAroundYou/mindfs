package kanban

import (
	"context"
	"errors"
)

// ErrProjectGrantUnsupported identifies the retired Task Router grant path.
// The user can submit a new request through the project conversation.
var ErrProjectGrantUnsupported = errors.New("one-time task grant cannot start a task without an existing workflow; submit the request through the project conversation")

// CheckOneTimeTaskGrantSupported is a read-only preflight before consuming a
// grant. Existing workflows continue through the normal RunNow path.
func (s *Service) CheckOneTimeTaskGrantSupported(ctx context.Context, rootID, taskID string) error {
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if isTerminalStatus(task.Status) || task.ArchivedAt != "" {
		return ErrTaskClosed
	}
	_, hasWorkflow, err := s.runflowForTask(ctx, store, task.ID)
	if err != nil {
		return err
	}
	if !hasWorkflow {
		if ready, err := ordinaryInitialReady(ctx, store, taskID); err != nil {
			return err
		} else if ready {
			return checkOrdinaryPermitEntry(ctx, store, taskID)
		}
		return ErrProjectGrantUnsupported
	}
	return nil
}

// A permit must reach an agent without executing or parking on an earlier node.
func checkOrdinaryPermitEntry(ctx context.Context, store *TaskStore, taskID string) error {
	msg, err := store.MessageQueue().GetMessage(ctx, "project-initial-"+taskID)
	if err != nil {
		return err
	}
	p, err := decodeTaskMessagePayload(msg.PayloadJSON)
	if err != nil {
		return err
	}
	if p.WorkflowChoice != CommentWorkflowChoiceSpecified {
		return nil
	}
	if p.ProjectWorkflowSnapshot == nil {
		return ErrProjectGrantUnsupported
	}
	graph := p.ProjectWorkflowSnapshot.Graph
	incoming := make(map[string]bool, len(graph.Edges))
	for _, edge := range graph.Edges {
		incoming[edge.To] = true
	}
	found := false
	for _, node := range graph.Nodes {
		if incoming[node.ID] {
			continue
		}
		if node.Kind != NodeKindAgent {
			return ErrProjectGrantUnsupported
		}
		found = true
	}
	if !found {
		return ErrProjectGrantUnsupported
	}
	return nil
}
