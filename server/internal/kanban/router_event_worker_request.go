package kanban

import (
	"context"
	"errors"
	"strings"
	"time"
)

// AppendWorkerAuditActivity records a visible audit row after a worker passes a
// self-managed L2 write with --confirm --reason. The row lives in the task
// activity stream so a human can see exactly what the worker changed and why.
func (s *Service) AppendWorkerAuditActivity(
	ctx context.Context,
	rootID, taskID, sessionKey, action, reason string,
) (*TaskActivity, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, errors.New("worker audit requires a task id")
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return nil, err
	}
	audit := &TaskActivity{
		ID:         newID("act"),
		TaskID:     taskID,
		RootID:     strings.TrimSpace(rootID),
		Type:       ActivityTypeSystemEvent,
		Author:     "system",
		Role:       "system",
		Body:       "[Worker 自管操作] " + strings.TrimSpace(action) + ": " + strings.TrimSpace(reason),
		SessionKey: strings.TrimSpace(sessionKey),
		CreatedAt:  time.Now().UTC(),
	}
	if err := NewActivityStore(store.db).Insert(ctx, audit); err != nil {
		return nil, err
	}
	return audit, nil
}
