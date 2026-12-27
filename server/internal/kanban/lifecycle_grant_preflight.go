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
		return ErrProjectGrantUnsupported
	}
	return nil
}
