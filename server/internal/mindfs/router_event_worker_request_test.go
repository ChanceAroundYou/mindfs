package mindfs

import (
	"context"
	"encoding/json"
	"testing"
)

func TestAppendWorkerAuditEventWritesTaskTimelineEvent(t *testing.T) {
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

	if err := svc.AppendWorkerAuditEvent(ctx, root.ID, "task-1", "sess-1", "task.message", "progressing my own task"); err != nil {
		t.Fatalf("AppendWorkerAuditEvent: %v", err)
	}

	events, err := store.ListEvents(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	var audit TaskEvent
	for _, event := range events {
		if event.Type == WorkerAuditEventType {
			audit = event
		}
	}
	if audit.ID == "" {
		t.Fatalf("worker audit event missing from task timeline: %+v", events)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(audit.Payload), &payload); err != nil {
		t.Fatalf("audit payload: %v", err)
	}
	if payload["action"] != "task.message" || payload["reason"] != "progressing my own task" || payload["session_key"] != "sess-1" {
		t.Fatalf("audit payload misses action/reason/session: %+v", payload)
	}

	listed, err := NewActivityStore(store.db).List(ctx, "task-1")
	if err != nil {
		t.Fatalf("list activities: %v", err)
	}
	if len(listed) != 0 {
		t.Fatalf("worker audit must not write activity rows, got %+v", listed)
	}
}

func TestAppendWorkerAuditEventRequiresTask(t *testing.T) {
	svc, root := newTestService(t, &fakeRunner{})
	if err := svc.AppendWorkerAuditEvent(context.Background(), root.ID, "", "sess-1", "task.message", "why"); err == nil {
		t.Fatal("missing task id must fail")
	}
}
