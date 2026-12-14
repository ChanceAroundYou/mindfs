package kanban

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"mindfs/server/internal/fs"
)

// G-YQ 单设备单库：两个 root 的 .link 都指向同一设备库文件时，
//  1. NewTaskStore 打开的是 link 指向的库，而不是各自的 legacy 路径。
//  2. 任务号按 root 独立从 1 起（MAX 带 root_id 条件）。
//  3. ListTasks 只返回本 root 的任务（Store 构造时钉死 rootID）。
//  4. (root_id, task_number) 唯一索引拒绝同 root 同号，允许跨 root 同号。
//  5. link 指向不存在的路径 → 报错，不静默新建空库。
func TestTaskDBLinkSharedDeviceDBIsolatesRoots(t *testing.T) {
	tmp := t.TempDir()
	deviceDB := filepath.Join(tmp, "device", "task-kanban.db")
	if err := os.MkdirAll(filepath.Dir(deviceDB), 0o755); err != nil {
		t.Fatal(err)
	}
	// 迁移脚本的职责是先建设备库再写 link；这里以空文件模拟已建好的设备库。
	if err := os.WriteFile(deviceDB, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	rootA := fs.NewRootInfo("rootA", "rootA", filepath.Join(tmp, "a"))
	rootB := fs.NewRootInfo("rootB", "rootB", filepath.Join(tmp, "b"))
	for _, root := range []fs.RootInfo{rootA, rootB} {
		meta, err := root.EnsureMetaDir()
		if err != nil {
			t.Fatal(err)
		}
		linkFile := filepath.Join(meta, filepath.FromSlash(taskDBMetaPath)+taskDBLinkExt)
		if err := os.MkdirAll(filepath.Dir(linkFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(linkFile, []byte(deviceDB+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	ctx := context.Background()
	storeA, err := NewTaskStore(rootA)
	if err != nil {
		t.Fatalf("NewTaskStore A: %v", err)
	}
	defer storeA.Close()
	storeB, err := NewTaskStore(rootB)
	if err != nil {
		t.Fatalf("NewTaskStore B: %v", err)
	}
	defer storeB.Close()

	// 设备库文件应已被建（link 目标），legacy 路径不应被碰。
	if _, err := os.Stat(deviceDB); err != nil {
		t.Fatalf("device db not created via link: %v", err)
	}

	mk := func(store *TaskStore, rootID, name string) Task {
		created, err := store.CreateTask(ctx, Task{
			ID:             "t-" + name,
			RootID:         rootID,
			Status:         "pending",
			WorktreeRootID: rootID,
		}, TaskEvent{ID: "ev-" + name, TaskID: "t-" + name, Type: "created"})
		if err != nil {
			t.Fatalf("CreateTask %s: %v", name, err)
		}
		return created
	}
	a1 := mk(storeA, "rootA", "a1")
	a2 := mk(storeA, "rootA", "a2")
	b1 := mk(storeB, "rootB", "b1")

	if a1.TaskNumber != 1 || a2.TaskNumber != 2 {
		t.Fatalf("rootA numbers = %d,%d want 1,2", a1.TaskNumber, a2.TaskNumber)
	}
	if b1.TaskNumber != 1 {
		t.Fatalf("rootB first number = %d, want 1 (per-root numbering)", b1.TaskNumber)
	}

	listA, err := storeA.ListTasks(ctx, ListTasksOptions{})
	if err != nil {
		t.Fatalf("ListTasks A: %v", err)
	}
	if len(listA) != 2 {
		t.Fatalf("rootA visible = %d, want 2 (no cross-root leak)", len(listA))
	}
	listB, err := storeB.ListTasks(ctx, ListTasksOptions{})
	if err != nil {
		t.Fatalf("ListTasks B: %v", err)
	}
	if len(listB) != 1 {
		t.Fatalf("rootB visible = %d, want 1", len(listB))
	}

	// 同号跨 root 允许；同 root 同号被唯一索引拒绝。
	legacyCols := `id, task_number, root_id, task_template_id, task_template_name, template_snapshot_json, create_worktree, worktree_branch_mode, current_stage_index, status, main_session_key, worktree_root_id, aux_ask_user_waiting, aux_has_plan, aux_has_todos, aux_has_task, created_at, updated_at, labels_json, task_stages_json, task_type`
	if _, err := storeA.db.ExecContext(ctx,
		`INSERT INTO tasks (`+legacyCols+`) VALUES ('dup', 1, 'rootA', '', '', '', 0, '', 0, 'pending', '', '', 0, 0, 0, 0, '', '', '', '[]', 'conversation')`); err == nil {
		t.Fatal("duplicate (root_id, task_number) must be rejected")
	}
	if _, err := storeA.db.ExecContext(ctx,
		`INSERT INTO tasks (`+legacyCols+`) VALUES ('okdup', 1, 'rootC', '', '', '', 0, '', 0, 'pending', '', '', 0, 0, 0, 0, '', '', '', '[]', 'conversation')`); err != nil {
		t.Fatalf("same number different root must be allowed: %v", err)
	}
}

func TestTaskDBLinkMissingTargetRejected(t *testing.T) {
	tmp := t.TempDir()
	root := fs.NewRootInfo("root", "root", filepath.Join(tmp, "r"))
	meta, err := root.EnsureMetaDir()
	if err != nil {
		t.Fatal(err)
	}
	linkFile := filepath.Join(meta, filepath.FromSlash(taskDBMetaPath)+taskDBLinkExt)
	if err := os.MkdirAll(filepath.Dir(linkFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(linkFile, []byte(filepath.Join(tmp, "gone", "task-kanban.db")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewTaskStore(root); err == nil {
		t.Fatal("missing link target must be rejected, not silently replaced")
	}
}
