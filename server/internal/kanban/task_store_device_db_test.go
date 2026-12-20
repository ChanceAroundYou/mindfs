package kanban

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/server/internal/fs"
)

// G-ZL 设备单库（link 已废除）：任务库只存在于设备配置目录的固定一个文件。
//  1. XDG_CONFIG_HOME 指向临时目录时，两个 root 解析到同一个设备库文件。
//  2. 任务号按 root 独立从 1 起（MAX 带 root_id 条件）。
//  3. ListTasks 只返回本 root 的任务（Store 构造时钉死 rootID）。
//  4. (root_id, task_number) 唯一索引拒绝同 root 同号，允许跨 root 同号。
//  5. 开库不在项目根目录留下 task-kanban.db / .link 任何痕迹。
func TestTaskDBDeviceSingleFileIsolatesRoots(t *testing.T) {
	tmp := t.TempDir()
	// 走生产路径逻辑：TestTaskDBDirEnv 清空 → 设备配置目录（XDG_CONFIG_HOME 可重定向）。
	t.Setenv(TestTaskDBDirEnv, "")
	configHome := filepath.Join(tmp, "xdg")
	t.Setenv("XDG_CONFIG_HOME", configHome)
	deviceDB := filepath.Join(configHome, "mindfs", "task-kanban.db")

	rootA := fs.NewRootInfo("rootA", "rootA", filepath.Join(tmp, "a"))
	rootB := fs.NewRootInfo("rootB", "rootB", filepath.Join(tmp, "b"))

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

	// 两个 root 必须解析到同一个设备库文件。
	pathA, err := taskDBPath(rootA)
	if err != nil {
		t.Fatalf("taskDBPath A: %v", err)
	}
	pathB, err := taskDBPath(rootB)
	if err != nil {
		t.Fatalf("taskDBPath B: %v", err)
	}
	if pathA != pathB || pathA != deviceDB {
		t.Fatalf("paths = %q, %q, want both %q", pathA, pathB, deviceDB)
	}
	if _, err := os.Stat(deviceDB); err != nil {
		t.Fatalf("device db not created: %v", err)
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

	// 项目根目录不得出现任何 task 库痕迹（连 .mindfs/tasks 目录都不该被建出来）。
	for _, root := range []fs.RootInfo{rootA, rootB} {
		legacyDir := filepath.Join(root.RootPath, ".mindfs", "tasks")
		if _, err := os.Stat(legacyDir); err == nil {
			t.Fatalf("project root has task db dir: %s", legacyDir)
		}
	}
}

// legacy 路径与 .link 文件一律忽略：link 指向不存在的目标也不再报错（旧行为是
// 拒绝启动）；legacy 库不再是数据源；两者原样留在盘上，代码不读、不写、不删。
func TestTaskDBIgnoresLegacyAndLink(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv(TestTaskDBDirEnv, "")
	configHome := filepath.Join(tmp, "xdg")
	t.Setenv("XDG_CONFIG_HOME", configHome)
	deviceDB := filepath.Join(configHome, "mindfs", "task-kanban.db")

	root := fs.NewRootInfo("root", "root", filepath.Join(tmp, "r"))
	meta, err := root.EnsureMetaDir()
	if err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(meta, "tasks", "task-kanban.db")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("not a database"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkFile := legacy + ".link"
	missingTarget := filepath.Join(tmp, "gone", "task-kanban.db")
	if err := os.WriteFile(linkFile, []byte(missingTarget+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	path, err := taskDBPath(root)
	if err != nil {
		t.Fatalf("taskDBPath with legacy+link present: %v", err)
	}
	if path != deviceDB {
		t.Fatalf("taskDBPath = %q, want device db %q", path, deviceDB)
	}

	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore must not fail on legacy/link: %v", err)
	}
	defer store.Close()

	list, err := store.ListTasks(context.Background(), ListTasksOptions{})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("visible = %d, want 0 (legacy must not be the source)", len(list))
	}
	if _, err := os.Stat(deviceDB); err != nil {
		t.Fatalf("device db not created: %v", err)
	}
	// 残留文件原样保留：清不清由运维决定，代码不碰。
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("legacy db must be left untouched: %v", err)
	}
	if _, err := os.Stat(linkFile); err != nil {
		t.Fatalf("link file must be left untouched: %v", err)
	}
}

// 测试覆盖模式（TestTaskDBDirEnv）：不同 root 落在不同文件（同 root ID 的
// 用例互不串数据），同一 root  reopening 落回同一文件。
func TestTaskDBTestDirIsolatesPerRoot(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(TestTaskDBDirEnv, dir)

	rootA := fs.NewRootInfo("root", "root", filepath.Join(dir, "a"))
	rootB := fs.NewRootInfo("root", "root", filepath.Join(dir, "b"))

	pathA, err := taskDBPath(rootA)
	if err != nil {
		t.Fatal(err)
	}
	pathB, err := taskDBPath(rootB)
	if err != nil {
		t.Fatal(err)
	}
	if pathA == pathB {
		t.Fatalf("different roots share test db file %q", pathA)
	}
	if !strings.HasPrefix(pathA, dir+string(os.PathSeparator)) || !strings.HasPrefix(pathB, dir+string(os.PathSeparator)) {
		t.Fatalf("test db files must live under override dir: %q, %q", pathA, pathB)
	}
	pathA2, err := taskDBPath(rootA)
	if err != nil {
		t.Fatal(err)
	}
	if pathA != pathA2 {
		t.Fatalf("same root must reopen the same file: %q != %q", pathA, pathA2)
	}
}
