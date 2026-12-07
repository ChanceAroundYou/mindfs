package kanban

import (
	"context"
	"strings"
	"testing"
)

func TestAppendWorkerAuditActivityWritesVisibleSystemEvent(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	if _, err := store.CreateTask(ctx, Task{ID: "task-1", RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: "task-1-event", TaskID: "task-1", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	act, err := svc.AppendWorkerAuditActivity(ctx, root.ID, "task-1", "sess-1", "task.message", "progressing my own task")
	if err != nil {
		t.Fatalf("AppendWorkerAuditActivity: %v", err)
	}
	if act == nil || act.Type != ActivityTypeSystemEvent {
		t.Fatalf("audit activity = %+v", act)
	}
	if !strings.Contains(act.Body, "[Worker 自管操作]") || !strings.Contains(act.Body, "task.message") || !strings.Contains(act.Body, "progressing my own task") {
		t.Fatalf("audit body misses marker/action/reason: %q", act.Body)
	}
	if act.SessionKey != "sess-1" || act.RootID != root.ID || act.TaskID != "task-1" {
		t.Fatalf("audit scope mismatch: %+v", act)
	}

	listed, err := NewActivityStore(store.db).List(ctx, "task-1")
	if err != nil {
		t.Fatalf("list activities: %v", err)
	}
	found := false
	for _, item := range listed {
		if item.ID == act.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("audit activity not persisted: %+v", listed)
	}
}

func TestAppendWorkerAuditActivityRequiresTask(t *testing.T) {
	svc, root := newTestService(t, &fakeRunner{})
	if _, err := svc.AppendWorkerAuditActivity(context.Background(), root.ID, "", "sess-1", "task.message", "why"); err == nil {
		t.Fatal("missing task id must fail")
	}
}
