package usecase

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

// 会话「工作区」面板的服务端编排测试。
//
// 覆盖的是真行为，不是形状：
//   - repoint 进 worktree 后，快照里 cwd / 占用者要对得上；
//   - 关闭会先搬走会话、再安全拆目录，并对「别人占用 / 有未提交改动」拒绝；
//   - 合并先干跑判定，冲突时带文件清单失败且主 checkout 一个字节不动。

type worktreeTestRegistry struct {
	repointTestRegistry
	broadcasts int
}

func (r *worktreeTestRegistry) BroadcastSessionMetaUpdated(string, *session.Session) {
	r.broadcasts++
}

func setupWorktreeRepo(t *testing.T) (rootDir, wtPath, branch string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	rootDir = t.TempDir()
	runUsecaseGit(t, rootDir, "init", "-b", "main")
	runUsecaseGit(t, rootDir, "config", "user.email", "test@example.com")
	runUsecaseGit(t, rootDir, "config", "user.name", "Test User")
	mustWriteFile(t, filepath.Join(rootDir, "note.txt"), "base\n")
	runUsecaseGit(t, rootDir, "add", "note.txt")
	runUsecaseGit(t, rootDir, "commit", "-m", "initial")
	branch = "session-1129-01"
	runUsecaseGit(t, rootDir, "branch", branch)
	wtPath = filepath.Join(rootDir, ".worktree", branch)
	runUsecaseGit(t, rootDir, "worktree", "add", wtPath, branch)
	return rootDir, wtPath, branch
}

func newWorktreeTestService(t *testing.T, rootDir string) (Service, *worktreeTestRegistry, *session.Manager) {
	t.Helper()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	reg := &worktreeTestRegistry{repointTestRegistry: repointTestRegistry{root: root, manager: manager}}
	return Service{Registry: reg}, reg, manager
}

func createWorktreeSession(t *testing.T, manager *session.Manager, name string) *session.Session {
	t.Helper()
	sess, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: name})
	if err != nil {
		t.Fatalf("create session %q: %v", name, err)
	}
	return sess
}

func TestSessionWorktreeStateReportsCurrentWorktree(t *testing.T) {
	rootDir, wtPath, branch := setupWorktreeRepo(t)
	service, _, manager := newWorktreeTestService(t, rootDir)
	ctx := context.Background()
	sess := createWorktreeSession(t, manager, "owner")
	if _, err := manager.SetWorkDir(ctx, sess.Key, wtPath); err != nil {
		t.Fatalf("set work_dir: %v", err)
	}

	state, err := service.SessionWorktreeState(ctx, "mindfs", sess.Key)
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	if !state.RepoOK {
		t.Fatal("repo_ok 应为 true")
	}
	if !state.CwdIsWorktree || state.CwdBranch != branch {
		t.Fatalf("cwd 应为 worktree %q，得到 is_worktree=%v branch=%q", branch, state.CwdIsWorktree, state.CwdBranch)
	}
	var found bool
	for _, item := range state.Worktrees {
		if item.Path != filepath.Clean(wtPath) {
			continue
		}
		found = true
		if !item.CurrentCwd {
			t.Error("当前 cwd 的 worktree 应标 current_cwd")
		}
		if len(item.Owners) != 1 || item.Owners[0].SessionKey != sess.Key {
			t.Fatalf("占用者应为当前会话，得到 %+v", item.Owners)
		}
	}
	if !found {
		t.Fatalf("快照里没有 worktree %s：%+v", wtPath, state.Worktrees)
	}
}

func TestCloseSessionWorktreeRefusesOtherOwner(t *testing.T) {
	rootDir, wtPath, _ := setupWorktreeRepo(t)
	service, _, manager := newWorktreeTestService(t, rootDir)
	ctx := context.Background()
	ownerA := createWorktreeSession(t, manager, "A")
	ownerB := createWorktreeSession(t, manager, "B")
	for _, sess := range []*session.Session{ownerA, ownerB} {
		if _, err := manager.SetWorkDir(ctx, sess.Key, wtPath); err != nil {
			t.Fatalf("set work_dir: %v", err)
		}
	}

	_, _, err := service.ApplySessionWorktreeAction(ctx, SessionWorktreeActionInput{
		RootID: "mindfs", Key: ownerA.Key, Action: "close", TargetPath: wtPath,
	})
	if err == nil {
		t.Fatal("被另一个会话占用时应拒绝关闭")
	}
	if !strings.Contains(err.Error(), "B") {
		t.Fatalf("错误应指出占用者 B，得到 %v", err)
	}
	if _, statErr := os.Stat(wtPath); statErr != nil {
		t.Fatal("拒绝关闭后目录应仍然存在")
	}
}

func TestCloseSessionWorktreeMovesSessionOutAndRemovesDir(t *testing.T) {
	rootDir, wtPath, _ := setupWorktreeRepo(t)
	service, reg, manager := newWorktreeTestService(t, rootDir)
	ctx := context.Background()
	sess := createWorktreeSession(t, manager, "solo")
	if _, err := manager.SetWorkDir(ctx, sess.Key, wtPath); err != nil {
		t.Fatalf("set work_dir: %v", err)
	}

	state, _, err := service.ApplySessionWorktreeAction(ctx, SessionWorktreeActionInput{
		RootID: "mindfs", Key: sess.Key, Action: "close", TargetPath: wtPath,
	})
	if err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, statErr := os.Stat(wtPath); !os.IsNotExist(statErr) {
		t.Fatalf("关闭后目录应移除，stat err=%v", statErr)
	}
	updated, err := manager.Get(ctx, sess.Key, 0)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if updated.WorkDir != "" {
		t.Fatalf("会话应搬回主 checkout（work_dir 清空），得到 %q", updated.WorkDir)
	}
	if reg.broadcasts == 0 {
		t.Fatal("搬回主 checkout 后应广播 session.meta.updated")
	}
	for _, item := range state.Worktrees {
		if item.Path == filepath.Clean(wtPath) {
			t.Fatalf("快照里仍列着已关闭的 worktree：%+v", item)
		}
	}
}

func TestCloseSessionWorktreeDirtyNeedsForce(t *testing.T) {
	rootDir, wtPath, _ := setupWorktreeRepo(t)
	service, _, manager := newWorktreeTestService(t, rootDir)
	ctx := context.Background()
	sess := createWorktreeSession(t, manager, "dirty")
	if _, err := manager.SetWorkDir(ctx, sess.Key, wtPath); err != nil {
		t.Fatalf("set work_dir: %v", err)
	}
	mustWriteFile(t, filepath.Join(wtPath, "note.txt"), "uncommitted\n")

	_, _, err := service.ApplySessionWorktreeAction(ctx, SessionWorktreeActionInput{
		RootID: "mindfs", Key: sess.Key, Action: "close", TargetPath: wtPath,
	})
	if err == nil {
		t.Fatal("有未提交改动且未 force 时应拒绝关闭")
	}
	if !strings.Contains(err.Error(), "未提交") {
		t.Fatalf("错误应提示未提交改动，得到 %v", err)
	}
	if _, statErr := os.Stat(wtPath); statErr != nil {
		t.Fatal("拒绝关闭后目录应仍然存在")
	}

	if _, _, err := service.ApplySessionWorktreeAction(ctx, SessionWorktreeActionInput{
		RootID: "mindfs", Key: sess.Key, Action: "close", TargetPath: wtPath, Force: true,
	}); err != nil {
		t.Fatalf("force close: %v", err)
	}
	if _, statErr := os.Stat(wtPath); !os.IsNotExist(statErr) {
		t.Fatalf("force 关闭后目录应移除，stat err=%v", statErr)
	}
}

func TestMergeSessionWorktreeConflictReturnsFilesAndLeavesMainUntouched(t *testing.T) {
	rootDir, wtPath, _ := setupWorktreeRepo(t)
	service, _, manager := newWorktreeTestService(t, rootDir)
	ctx := context.Background()
	sess := createWorktreeSession(t, manager, "merger")

	// 制造真正的冲突：两边各自把 note.txt 改成不同内容。
	mustWriteFile(t, filepath.Join(wtPath, "note.txt"), "feature side\n")
	runUsecaseGit(t, wtPath, "add", "note.txt")
	runUsecaseGit(t, wtPath, "commit", "-m", "feature")
	mustWriteFile(t, filepath.Join(rootDir, "note.txt"), "main side\n")
	runUsecaseGit(t, rootDir, "add", "note.txt")
	runUsecaseGit(t, rootDir, "commit", "-m", "main")
	headBefore := strings.TrimSpace(runUsecaseGit(t, rootDir, "rev-parse", "HEAD"))

	_, _, err := service.ApplySessionWorktreeAction(ctx, SessionWorktreeActionInput{
		RootID: "mindfs", Key: sess.Key, Action: "merge", SourcePath: wtPath,
	})
	if err == nil {
		t.Fatal("冲突分支合并应失败")
	}
	var actionErr *WorktreeActionError
	if !errors.As(err, &actionErr) {
		t.Fatalf("应以 WorktreeActionError 返回冲突文件，得到 %T: %v", err, err)
	}
	if len(actionErr.Files) == 0 || actionErr.Files[0] != "note.txt" {
		t.Fatalf("冲突文件应含 note.txt，得到 %+v", actionErr.Files)
	}
	headAfter := strings.TrimSpace(runUsecaseGit(t, rootDir, "rev-parse", "HEAD"))
	if headBefore != headAfter {
		t.Fatalf("冲突预检失败不应改动主 checkout：before=%s after=%s", headBefore, headAfter)
	}
}