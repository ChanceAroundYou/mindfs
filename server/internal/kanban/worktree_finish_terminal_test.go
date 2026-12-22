package kanban

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// readRepoFile 读 kanban 包内的源文件，供「这一侧**要**有那个调用」的反向断言用。
func readRepoFile(t *testing.T, name string) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test source file")
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(raw)
}

// 收尾回合要落到会话上：没有节点执行端口就显式失败，
// 而不是留一个永远不动的「收尾中」。
func TestBeginFinishWorktreeRefusesWithoutNodeRunner(t *testing.T) {
	mainDir := newGitRoot(t)
	worktreePath := filepath.Join(mainDir, ".worktree", "task-1")
	gitForTest(t, mainDir, "worktree", "add", "-q", "-b", "task-1", worktreePath)

	root := fs.NewRootInfo("root", "root", mainDir)
	svc := NewService(testRoots{root: root})
	svc.SetWriterGate(NewWriterGate())
	svc.SetRunner(&fakeRunner{})
	detail, err := svc.CreateTask(context.Background(), CreateTaskInput{
		RootID:             root.ID,
		Input:              "just a description",
		CreateWorktree:     true,
		WorktreeBranchMode: "existing",
		WorktreeBranch:     "task-1",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	pinWorktree(t, store, detail.Task, root.ID, worktreePath)
	parkAtWaitingUser(t, svc, root.ID, detail.Task.ID)

	if _, err := svc.BeginFinishWorktree(context.Background(), BeginFinishInput{
		RootID: root.ID, TaskID: detail.Task.ID,
	}); err == nil || !strings.Contains(err.Error(), "收尾执行端口未配置") {
		t.Fatalf("a finish turn with no executor must be refused, got %v", err)
	}
}

// 终态任务也能发起收尾，但收尾流程不再把任务改回 running：终态、completed_at
// 与节点业务结果都保持不变。收尾失败也只记事实与事件，不能破坏已经成立的业务结果。
func TestBeginFinishWorktreePreservesTerminalTasks(t *testing.T) {
	for _, status := range []string{StatusSuccess, StatusCancelled, StatusCancelled} {
		t.Run(status, func(t *testing.T) {
			ctx := context.Background()
			svc, root, _, _ := finishFixture(t, "")
			store, err := svc.taskStore(root.ID)
			if err != nil {
				t.Fatalf("taskStore: %v", err)
			}
			task := mustGetTask(t, svc, root.ID, finishTaskID(t, svc, root.ID))
			terminalAt := time.Now().UTC()
			task.Status = status
			task.CompletedAt = terminalAt.Format(time.RFC3339Nano)
			if err := store.UpdateTask(ctx, task); err != nil {
				t.Fatalf("park terminal: %v", err)
			}
			if err := svc.SetTaskMainSessionKey(ctx, root.ID, task.ID, "sess-main"); err != nil {
				t.Fatalf("SetTaskMainSessionKey: %v", err)
			}

			runner := wireFinishNodeRunner(t, svc, "收尾完成\n"+"[WORKTREE-FINISH-DONE]")
			if _, err := svc.BeginFinishWorktree(ctx, BeginFinishInput{
				RootID: root.ID, TaskID: task.ID,
			}); err != nil {
				t.Fatalf("BeginFinishWorktree on a %s task must work, got %v", status, err)
			}
			waitFinishIdle(t, svc, root.ID, task.ID)
			if runner.calls() != 1 {
				t.Fatalf("finish runner calls = %d, want 1", runner.calls())
			}

			after, err := store.GetTask(ctx, task.ID)
			if err != nil {
				t.Fatalf("GetTask after: %v", err)
			}
			if after.Status != status {
				t.Fatalf("terminal status changed: got %q, want %q", after.Status, status)
			}
			if after.CompletedAt != task.CompletedAt {
				t.Fatalf("completed_at changed: got %q, want %q", after.CompletedAt, task.CompletedAt)
			}
		})
	}
}

// 复活只解决「AddStage 不推进」；worktree 目录不在了仍然无从收尾。
// 这条不能因为放开终态而丢掉 —— 该点的是重建按钮。
func TestBeginFinishWorktreeStillRefusesTerminalTaskWithoutWorktree(t *testing.T) {
	svc, root, _, worktreePath := finishFixture(t, "")
	task := mustGetTask(t, svc, root.ID, finishTaskID(t, svc, root.ID))
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	task.Status = StatusSuccess
	if err := store.UpdateTask(context.Background(), task); err != nil {
		t.Fatalf("park terminal: %v", err)
	}
	if err := os.RemoveAll(worktreePath); err != nil {
		t.Fatalf("remove worktree: %v", err)
	}

	if _, err := svc.BeginFinishWorktree(context.Background(), BeginFinishInput{
		RootID: root.ID, TaskID: task.ID,
	}); err == nil || !strings.Contains(err.Error(), "worktree 已不存在") {
		t.Fatalf("a terminal task without a worktree must still be refused, got %v", err)
	}
}

// 被拒绝的终态任务必须**原样躺着**：复活发生在所有校验之后，早一步就会先把
// 状态改成 waiting_user 再返回错误 —— 板上于是多出一个「在动」却没人跑的任务，
// 而用户连一个明确的报错都没拿到。这条钉的是**顺序**，不是判据。
func TestBeginFinishWorktreeLeavesTerminalTaskUntouchedWhenRefused(t *testing.T) {
	cases := []struct {
		name    string
		wantErr string
		prepare func(task *Task)
	}{
		{
			name:    "no node runner",
			wantErr: "收尾执行端口未配置",
			prepare: func(*Task) {},
		},
		{
			name:    "worktree directory is gone",
			wantErr: "worktree 已不存在",
			prepare: func(task *Task) {
				_ = os.RemoveAll(task.WorktreePath)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, root, _, _ := finishFixture(t, "")
			store, err := svc.taskStore(root.ID)
			if err != nil {
				t.Fatalf("taskStore: %v", err)
			}
			task := mustGetTask(t, svc, root.ID, finishTaskID(t, svc, root.ID))
			completedAt := time.Now().UTC().Format(time.RFC3339Nano)
			task.Status = StatusSuccess
			task.CompletedAt = completedAt
			tc.prepare(&task)
			if err := store.UpdateTask(context.Background(), task); err != nil {
				t.Fatalf("park terminal: %v", err)
			}
			before, err := store.GetTask(context.Background(), task.ID)
			if err != nil {
				t.Fatalf("GetTask before: %v", err)
			}

			if _, err := svc.BeginFinishWorktree(context.Background(), BeginFinishInput{
				RootID: root.ID, TaskID: task.ID,
			}); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want a %q refusal, got %v", tc.wantErr, err)
			}

			after, err := store.GetTask(context.Background(), task.ID)
			if err != nil {
				t.Fatalf("GetTask after: %v", err)
			}
			if after.Status != StatusSuccess || after.CompletedAt == "" {
				t.Fatalf("a refused terminal task must not be revived: status=%q completed_at=%q",
					after.Status, after.CompletedAt)
			}
			if after.WorktreePath != before.WorktreePath {
				t.Fatalf("a refused call must not touch worktree refs: %q → %q", before.WorktreePath, after.WorktreePath)
			}
		})
	}
}
