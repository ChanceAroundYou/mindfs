package kanban

import (
	"context"
	"testing"
	"time"
)

func TestTaskFirstStartPersistsAcrossPendingAndRetry(t *testing.T) {
	ctx := context.Background()
	store := newArchiveStore(t)
	task := seedArchiveTask(t, store, "first-start", StatusPending, time.Now().UTC(), "")
	if task.StartedAt != "" {
		t.Fatal("new task already started")
	}
	var first string
	for _, status := range []string{StatusRunning, StatusPending, StatusRunning} {
		task.Status = status
		task.LastError = ""
		if status == StatusPending {
			task.LastError = "interrupted"
		}
		if err := store.UpdateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		got, err := store.GetTask(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if first == "" {
			first = got.StartedAt
		}
		if first == "" || got.StartedAt != first || got.LastError != task.LastError {
			t.Fatalf("status=%s started=%q first=%q error=%q", status, got.StartedAt, first, got.LastError)
		}
	}
}

func TestTaskFirstStartDirectStatus(t *testing.T) {
	ctx := context.Background()
	store := newArchiveStore(t)
	task := seedArchiveTask(t, store, "direct-start", StatusPending, time.Now().UTC(), "")
	var first string
	for _, status := range []string{StatusRunning, StatusPending, StatusRunning} {
		if err := store.UpdateTaskStatus(ctx, task.ID, status, false); err != nil {
			t.Fatal(err)
		}
		got, err := store.GetTask(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if first == "" {
			first = got.StartedAt
		}
		if first == "" || got.StartedAt != first {
			t.Fatalf("status=%s started=%q first=%q", status, got.StartedAt, first)
		}
	}
}
