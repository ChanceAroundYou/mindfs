package kanban

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// S12 收尾兜底（E08）：任务记录的 worktree 路径变了或丢了（目录被手工搬走、
// 绑定落后于重建），但 worktree 注册表里还有这棵树的 active 项 —— 收尾必须
// 从注册表恢复真实路径继续合并，而不是把仍可收尾的树误报成 ErrWorktreeAbsent
// 或对着不存在的旧路径做 git 操作。已有的
// TestFinishTaskWorktreeUsesRegistryPathAndClosesEntry 里任务路径其实还可
// 用（走的是任务字段优先分支）；本文件制造「任务路径不可用」的真局面。
func TestFinishTaskWorktreeRecoversPathFromRegistryWhenTaskPathChanged(t *testing.T) {
	ctx := context.Background()

	t.Run("changed path falls back to registry entry", func(t *testing.T) {
		svc, root, mainDir, worktreePath := finishFixture(t, "from worktree\n")
		taskID := mustTaskID(t, svc, root.ID)
		store, err := svc.taskStore(root.ID)
		if err != nil {
			t.Fatalf("taskStore: %v", err)
		}
		task, err := store.GetTask(ctx, taskID)
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		// 模拟「路径变了」：任务钉到一个不存在的旧目录，真树还在原处。
		stalePath := filepath.Join(mainDir, ".worktree", "task-1-moved")
		pinWorktree(t, store, task, root.ID, stalePath)
		if _, err := store.UpsertWorktreeEntry(ctx, WorktreeEntry{
			TaskID: taskID, WorktreeID: "w-recovered", Branch: task.WorktreeBranch,
			Path: worktreePath, RootID: root.ID, State: WorktreeStateActive,
		}); err != nil {
			t.Fatalf("UpsertWorktreeEntry: %v", err)
		}

		if _, err := svc.FinishTaskWorktree(ctx, FinishWorktreeInput{
			RootID: root.ID, TaskID: taskID, DeleteBranch: true,
		}); err != nil {
			t.Fatalf("FinishTaskWorktree with changed task path: %v", err)
		}

		// 恢复真的发生了：活是从注册表那棵树合回主 checkout 的。
		data, err := os.ReadFile(filepath.Join(mainDir, "note.txt"))
		if err != nil || string(data) != "from worktree\n" {
			t.Fatalf("main checkout note.txt = %q (err=%v), want the worktree edit merged in", string(data), err)
		}
		if _, err := os.Stat(worktreePath); !os.IsNotExist(err) {
			t.Fatalf("recovered worktree path still exists after finish: stat err=%v", err)
		}
		closed, err := store.GetWorktreeEntry(ctx, taskID, "w-recovered")
		if err != nil {
			t.Fatalf("GetWorktreeEntry: %v", err)
		}
		if closed.State != WorktreeStateClosed {
			t.Fatalf("registry state = %q, want closed", closed.State)
		}
	})

	t.Run("missing path falls back to registry entry", func(t *testing.T) {
		svc, root, mainDir, worktreePath := finishFixture(t, "from registry\n")
		taskID := mustTaskID(t, svc, root.ID)
		store, err := svc.taskStore(root.ID)
		if err != nil {
			t.Fatalf("taskStore: %v", err)
		}
		task, err := store.GetTask(ctx, taskID)
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		// 模拟「绑定丢了」：任务上的 worktree 路径被清空。
		pinWorktree(t, store, task, root.ID, "")
		if _, err := store.UpsertWorktreeEntry(ctx, WorktreeEntry{
			TaskID: taskID, WorktreeID: "w-only-registry", Branch: task.WorktreeBranch,
			Path: worktreePath, RootID: root.ID, State: WorktreeStateActive,
		}); err != nil {
			t.Fatalf("UpsertWorktreeEntry: %v", err)
		}

		if _, err := svc.FinishTaskWorktree(ctx, FinishWorktreeInput{RootID: root.ID, TaskID: taskID}); err != nil {
			t.Fatalf("FinishTaskWorktree with missing task path: %v", err)
		}

		data, err := os.ReadFile(filepath.Join(mainDir, "note.txt"))
		if err != nil || string(data) != "from registry\n" {
			t.Fatalf("main checkout note.txt = %q (err=%v), want the worktree edit merged in", string(data), err)
		}
		closed, err := store.GetWorktreeEntry(ctx, taskID, "w-only-registry")
		if err != nil {
			t.Fatalf("GetWorktreeEntry: %v", err)
		}
		if closed.State != WorktreeStateClosed {
			t.Fatalf("registry state = %q, want closed", closed.State)
		}
	})
}
