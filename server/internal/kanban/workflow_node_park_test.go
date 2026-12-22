package kanban

import (
	"context"
	"testing"

	"mindfs/server/internal/fs"
)

// setupParkTestStore 原来借用 worker 生命周期测试的 setupWorkerTestStore；
// 那个文件随死代码删掉了（G-WTL），这里自带同款夹具。
func setupParkTestStore(t *testing.T) (*TaskStore, fs.RootInfo) {
	t.Helper()
	root := fs.NewRootInfo("park-test-root", "park-test-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, root
}

func TestNodeParkCreation(t *testing.T) {
	store, root := setupParkTestStore(t)
	ctx := context.Background()

	taskID := "task-park-test"
	if _, err := store.CreateTask(ctx, Task{ID: taskID, RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: taskID + "-event", TaskID: taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// Create park
	park, err := store.CreateNodePark(ctx, "node-run-1", taskID, "请确认诊断集是否完整")
	if err != nil {
		t.Fatalf("create park: %v", err)
	}

	if park.RunflowNodeID != "node-run-1" {
		t.Errorf("expected node_run_id node-run-1, got %s", park.RunflowNodeID)
	}
	if park.Question != "请确认诊断集是否完整" {
		t.Errorf("expected question, got %s", park.Question)
	}
	if park.Answered {
		t.Error("expected park not answered")
	}

	// Retrieve park
	retrieved, err := store.GetNodePark(ctx, "node-run-1")
	if err != nil {
		t.Fatalf("get park: %v", err)
	}
	if retrieved.Question != park.Question {
		t.Errorf("expected question %s, got %s", park.Question, retrieved.Question)
	}
}

func TestNodeParkAnswered(t *testing.T) {
	store, root := setupParkTestStore(t)
	ctx := context.Background()

	taskID := "task-park-answer-test"
	if _, err := store.CreateTask(ctx, Task{ID: taskID, RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: taskID + "-event", TaskID: taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// Create park
	_, err := store.CreateNodePark(ctx, "node-run-2", taskID, "诊断集是否通过")
	if err != nil {
		t.Fatalf("create park: %v", err)
	}

	// Mark as answered
	err = store.MarkNodeParkAnswered(ctx, "node-run-2", "诊断集已通过，20 trial 全过")
	if err != nil {
		t.Fatalf("mark answered: %v", err)
	}

	// Verify answered
	park, err := store.GetNodePark(ctx, "node-run-2")
	if err != nil {
		t.Fatalf("get park: %v", err)
	}
	if !park.Answered {
		t.Error("expected park answered")
	}
	if park.Answer != "诊断集已通过，20 trial 全过" {
		t.Errorf("expected answer, got %s", park.Answer)
	}
	if park.AnsweredAt == nil {
		t.Error("expected answered_at to be set")
	}
}

func TestListUnansweredParks(t *testing.T) {
	store, root := setupParkTestStore(t)
	ctx := context.Background()

	taskID := "task-park-list-test"
	if _, err := store.CreateTask(ctx, Task{ID: taskID, RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: taskID + "-event", TaskID: taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// Create 3 parks
	store.CreateNodePark(ctx, "node-run-3", taskID, "问题 1")
	store.CreateNodePark(ctx, "node-run-4", taskID, "问题 2")
	store.CreateNodePark(ctx, "node-run-5", taskID, "问题 3")

	// Answer one
	store.MarkNodeParkAnswered(ctx, "node-run-4", "答复 2")

	// List unanswered
	parks, err := store.ListUnansweredParks(ctx, taskID)
	if err != nil {
		t.Fatalf("list parks: %v", err)
	}

	if len(parks) != 2 {
		t.Errorf("expected 2 unanswered parks, got %d", len(parks))
	}
}
