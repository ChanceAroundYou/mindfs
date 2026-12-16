package kanban

import (
	"context"
	"testing"

	"mindfs/server/internal/fs"
)

func TestWorkerBindingUniquePerNode(t *testing.T) {
	store, root := setupWorkerTestStore(t)
	ctx := context.Background()

	// Create test task
	taskID := "task-worker-binding"
	if _, err := store.CreateTask(ctx, Task{ID: taskID, RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: taskID + "-event", TaskID: taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	nodeID := "test-node-1"

	// Create first Worker
	worker1, err := store.CreateWorker(ctx, taskID, nodeID, "attempt-1", "session-1", "claude", "sonnet", "/worktree", nil, nil)
	if err != nil {
		t.Fatalf("create worker 1: %v", err)
	}

	// Verify Worker exists
	active, err := store.GetActiveWorker(ctx, taskID, nodeID)
	if err != nil {
		t.Fatalf("get active worker: %v", err)
	}
	if active == nil {
		t.Fatal("expected active worker, got nil")
	}
	if active.ID != worker1.ID {
		t.Errorf("expected worker ID %s, got %s", worker1.ID, active.ID)
	}

	// Try to create second Worker (should fail due to unique constraint)
	worker2, err := store.CreateWorker(ctx, taskID, nodeID, "attempt-2", "session-2", "claude", "sonnet", "/worktree", nil, nil)
	if err == nil {
		t.Fatal("expected error creating second active worker, got nil")
	}
	t.Logf("Expected constraint violation: %v", err)

	// Terminate first Worker
	err = store.UpdateWorkerStatus(ctx, worker1.ID, "terminated", nil, nil)
	if err != nil {
		t.Fatalf("terminate worker: %v", err)
	}

	// Now create second Worker (should succeed)
	worker2, err = store.CreateWorker(ctx, taskID, nodeID, "attempt-2", "session-2", "claude", "sonnet", "/worktree", nil, nil)
	if err != nil {
		t.Fatalf("create worker after terminate: %v", err)
	}

	// Verify new active Worker
	active, err = store.GetActiveWorker(ctx, taskID, nodeID)
	if err != nil {
		t.Fatalf("get active worker after replace: %v", err)
	}
	if active == nil {
		t.Fatal("expected active worker after replace, got nil")
	}
	if active.ID != worker2.ID {
		t.Errorf("expected worker ID %s, got %s", worker2.ID, active.ID)
	}
}

func TestWorkerGeneration(t *testing.T) {
	store, root := setupWorkerTestStore(t)
	ctx := context.Background()

	taskID := "task-worker-generation"
	if _, err := store.CreateTask(ctx, Task{ID: taskID, RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: taskID + "-event", TaskID: taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	nodeID := "test-node-2"

	// Create initial Worker
	worker1, err := store.CreateWorker(ctx, taskID, nodeID, "attempt-1", "session-1", "claude", "sonnet", "/worktree", nil, nil)
	if err != nil {
		t.Fatalf("create worker 1: %v", err)
	}
	if worker1.Generation != 1 {
		t.Errorf("expected generation 1, got %d", worker1.Generation)
	}

	// Replace Worker
	worker2, err := store.ReplaceWorker(ctx, taskID, nodeID, "attempt-2", "session-2", "claude", "sonnet", "/worktree", "test replacement")
	if err != nil {
		t.Fatalf("replace worker: %v", err)
	}
	if worker2.Generation != 2 {
		t.Errorf("expected generation 2, got %d", worker2.Generation)
	}

	// Verify old Worker is terminated
	oldWorker, err := store.GetWorker(ctx, worker1.ID)
	if err != nil {
		t.Fatalf("get old worker: %v", err)
	}
	if oldWorker.Status != "terminated" {
		t.Errorf("expected old worker status terminated, got %s", oldWorker.Status)
	}
	if oldWorker.TerminatedAt == nil {
		t.Error("expected old worker terminated_at to be set")
	}
}

func TestWorkerStatusUpdates(t *testing.T) {
	store, root := setupWorkerTestStore(t)
	ctx := context.Background()

	taskID := "task-worker-status"
	if _, err := store.CreateTask(ctx, Task{ID: taskID, RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: taskID + "-event", TaskID: taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	nodeID := "test-node-3"
	processID := 12345
	processPGID := 12345

	worker, err := store.CreateWorker(ctx, taskID, nodeID, "attempt-1", "session-1", "claude", "sonnet", "/worktree", &processID, &processPGID)
	if err != nil {
		t.Fatalf("create worker: %v", err)
	}

	// Update to running
	err = store.UpdateWorkerStatus(ctx, worker.ID, "running", &processID, &processPGID)
	if err != nil {
		t.Fatalf("update status: %v", err)
	}

	retrieved, err := store.GetWorker(ctx, worker.ID)
	if err != nil {
		t.Fatalf("get worker: %v", err)
	}
	if retrieved.Status != "running" {
		t.Errorf("expected status running, got %s", retrieved.Status)
	}
	if retrieved.ProcessID == nil || *retrieved.ProcessID != processID {
		t.Error("expected process_id to be set")
	}

	// Update to stopped
	err = store.UpdateWorkerStatus(ctx, worker.ID, "stopped", nil, nil)
	if err != nil {
		t.Fatalf("update status to stopped: %v", err)
	}

	retrieved, err = store.GetWorker(ctx, worker.ID)
	if err != nil {
		t.Fatalf("get worker after stop: %v", err)
	}
	if retrieved.Status != "stopped" {
		t.Errorf("expected status stopped, got %s", retrieved.Status)
	}
}

// Helper functions

func setupWorkerTestStore(t *testing.T) (*TaskStore, fs.RootInfo) {
	t.Helper()

	root := fs.NewRootInfo("worker-test-root", "worker-test-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	return store, root
}