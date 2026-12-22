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

func (h *HTTPHandler) attachOverviewPendingAsks(ctx context.Context, items []kanban.TaskOverviewItem) error {
	lifecycle := h.pendingAskApprovalLifecycle()
	if lifecycle == nil {
		return nil
	}
	owner := h.approvalUserID()
	roots := make(map[string]map[string][]kanban.TaskPendingAsk)
	for i := range items {
		item := &items[i]
		item.Task.PendingAsks = nil
		if item.RootID == "" || item.RootID != item.Task.RootID {
			continue
		}
		byTask, ok := roots[item.RootID]
		if !ok {
			var err error
			byTask, err = lifecycle.UserTaskPendingAsks(ctx, item.RootID, owner)
			if err != nil {
				return err
			}
			roots[item.RootID] = byTask
		}
		item.Task.PendingAsks = byTask[item.Task.ID]
	}
	return nil
}
