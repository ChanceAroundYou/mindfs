package api

import (
	"context"
	"mindfs/server/internal/kanban"
	"testing"
	"time"
)

func TestTaskPendingListOwnerIsolation(t *testing.T) {
	h, _, _, l, root := setupPendingAskApprovalHTTP(t)
	ctx := context.Background()
	for id, user := range map[string]string{"a": "acct-1", "b": "acct-1", "foreign": "acct-2"} {
		mirrorApprovalToPendingAsk(t, ctx, l, id, time.Now().Add(time.Hour), map[string]any{"key": id}, user)
	}
	items := []kanban.TaskDetail{{Task: kanban.Task{ID: "task-1", RootID: root.ID}}, {Task: kanban.Task{ID: "other", RootID: root.ID}}}
	if err := h.attachTaskPendingAsks(ctx, root.ID, items); err != nil {
		t.Fatal(err)
	}
	if len(items[0].Task.PendingAsks) != 2 || len(items[1].Task.PendingAsks) != 0 {
		t.Fatal("wrong task or owner")
	}
	for _, a := range items[0].Task.PendingAsks {
		if a.ID == "foreign" {
			t.Fatal("wrong owner")
		}
	}
}
