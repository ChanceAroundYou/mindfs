package kanban

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// prepare（ensureTaskWorktreeReady）遇到已删除的任务 worktree 时自动重建。
//
// 活库现场：task_worktrees 里 55 行 active，只有 task-135 的目录还在。首页/节点
// 一执行就报「worktree 目录已不存在，点重建」，而重建入口在每张卡的菜单里，
// Router 和自动化路径都没有这个按钮。
//
// 自动重建不替用户做丢代码的决定：分支还在就接回原分支；分支确实没了才新建。

func removeWorktreeDir(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatalf("RemoveAll(%s): %v", path, err)
	}
}

func TestPrepareRebuildsDeletedWorktreeOnTheSameBranch(t *testing.T) {
	ctx := context.Background()
	mainDir := newGitRoot(t)
	svc, root, store := newTaskWorktreeService(t, mainDir)
	task, branch := createTaskWithWorktree(t, svc, root.ID)
	commitInDir(t, task.WorktreePath, "keep.txt", "keep me\n", "keep me")
	oldPath := task.WorktreePath
	removeWorktreeDir(t, oldPath)

	rebuilt, err := svc.ensureTaskWorktreeReady(ctx, store, task)
	if err != nil {
		t.Fatalf("ensureTaskWorktreeReady must rebuild a deleted worktree: %v", err)
	}
	if !worktreeDirUsable(rebuilt.WorktreePath) {
		t.Fatalf("worktree path = %q, want a usable directory", rebuilt.WorktreePath)
	}
	if got := strings.TrimSpace(gitForTest(t, rebuilt.WorktreePath, "rev-parse", "--abbrev-ref", "HEAD")); got != branch {
		t.Fatalf("rebuilt HEAD = %q, want the surviving branch %q (content must not be lost)", got, branch)
	}
	if got, err := os.ReadFile(rebuilt.WorktreePath + "/keep.txt"); err != nil || string(got) != "keep me\n" {
		t.Fatalf("rebuilt tree lost the branch content: content=%q err=%v", got, err)
	}
}

func TestPrepareRecreatesWorktreeWhenBranchWasDeletedToo(t *testing.T) {
	ctx := context.Background()
	mainDir := newGitRoot(t)
	svc, root, store := newTaskWorktreeService(t, mainDir)
	task, branch := createTaskWithWorktree(t, svc, root.ID)
	removeWorktreeDir(t, task.WorktreePath)
	// 目录和分支都没了：自动重建只能从主 checkout 重新切一条同名分支。
	if out, err := gitForTestErr(mainDir, "worktree", "prune"); err != nil {
		t.Fatalf("git worktree prune: %v (%s)", err, out)
	}
	if out, err := gitForTestErr(mainDir, "branch", "-D", branch); err != nil {
		t.Fatalf("git branch -D %s: %v (%s)", branch, err, out)
	}

	rebuilt, err := svc.ensureTaskWorktreeReady(ctx, store, task)
	if err != nil {
		t.Fatalf("ensureTaskWorktreeReady must recreate a fully deleted worktree: %v", err)
	}
	if !worktreeDirUsable(rebuilt.WorktreePath) {
		t.Fatalf("worktree path = %q, want a usable directory", rebuilt.WorktreePath)
	}
	if got := strings.TrimSpace(gitForTest(t, rebuilt.WorktreePath, "rev-parse", "--abbrev-ref", "HEAD")); got != branch {
		t.Fatalf("rebuilt HEAD = %q, want branch %q", got, branch)
	}
}

// gitForTestErr 是断言/夹具用的 git 包装：出错时保留输出，不直接 Fatal。
func gitForTestErr(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
