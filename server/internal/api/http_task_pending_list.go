package api

import (
	"context"
	"mindfs/server/internal/kanban"
)

func (h *HTTPHandler) attachTaskPendingAsks(ctx context.Context, rootID string, items []kanban.TaskDetail) error {
	l := h.pendingAskApprovalLifecycle()
	if l == nil || len(items) == 0 {
		return nil
	}
	byTask, err := l.UserTaskPendingAsks(ctx, rootID, h.approvalUserID())
	if err != nil {
		return err
	}
	for i := range items {
		t := &items[i].Task
		if t.RootID == rootID {
			t.PendingAsks = byTask[t.ID]
		}
	}
	return nil
}
