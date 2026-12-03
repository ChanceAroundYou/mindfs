package usecase

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// 普通聊天会话没有显式 WorkDir，但 watcher 因它写入工作树而记了 RelatedWorktree。
// 面板必须把这个活的工作树报成当前目录，而不是回落到主 checkout —— 回归：
// 会话 1795791170 在 .worktree 里提交，面板却显示主 checkout，同时又把它列为该
// 工作树的占用者，两个口径互相矛盾。
func TestSessionWorktreeStateUsesLiveRelatedWorktreeForPlainChat(t *testing.T) {
	rootDir, wtPath, branch := setupWorktreeRepo(t)
	service, _, manager := newWorktreeTestService(t, rootDir)
	ctx := context.Background()
	sess := createWorktreeSession(t, manager, "plain-chat")
	if _, err := manager.RecordRelatedWorktree(ctx, sess.Key, "mindfs", wtPath, branch, "head"); err != nil {
		t.Fatalf("record related worktree: %v", err)
	}

	state, err := service.SessionWorktreeState(ctx, "mindfs", sess.Key)
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	if state.RuntimeRootPath != filepath.Clean(wtPath) {
		t.Fatalf("runtime_root_path = %q, want %q", state.RuntimeRootPath, filepath.Clean(wtPath))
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
	}
	if !found {
		t.Fatalf("快照里没有 worktree %s：%+v", wtPath, state.Worktrees)
	}
}

// 会话在主 checkout 时 runtime_root_path 是空串（空 = 主 checkout），列表里的主项
// 仍要标成当前行，前端才能高亮它、并收起「切换」；但 CwdIsWorktree 必须保持 false，
// 否则会话会被误标成在 worktree 里。
func TestSessionWorktreeStateMarksMainCheckoutAsCurrent(t *testing.T) {
	rootDir, _, _ := setupWorktreeRepo(t)
	service, _, manager := newWorktreeTestService(t, rootDir)
	ctx := context.Background()
	sess := createWorktreeSession(t, manager, "main-dir")

	state, err := service.SessionWorktreeState(ctx, "mindfs", sess.Key)
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	if state.RuntimeRootPath != "" {
		t.Fatalf("runtime_root_path = %q, want empty (main checkout)", state.RuntimeRootPath)
	}
	if state.CwdIsWorktree {
		t.Fatalf("主 checkout 不应标 cwd_is_worktree")
	}
	var foundMain bool
	for _, item := range state.Worktrees {
		if !item.IsMain {
			continue
		}
		foundMain = true
		if !item.CurrentCwd {
			t.Error("主 checkout 应标 current_cwd")
		}
	}
	if !foundMain {
		t.Fatalf("快照里没有主 checkout：%+v", state.Worktrees)
	}
}

// 工作树排序需要「最后活跃时间」。用目录 mtime 作为口径：不额外跑 git log，
// 且工作树里写文件本来就会动 mtime。
func TestSessionWorktreeItemReportsLastActiveAt(t *testing.T) {
	rootDir, wtPath, branch := setupWorktreeRepo(t)
	service, _, manager := newWorktreeTestService(t, rootDir)
	ctx := context.Background()
	sess := createWorktreeSession(t, manager, "mtime")
	if _, err := manager.SetWorkDir(ctx, sess.Key, wtPath); err != nil {
		t.Fatalf("set work_dir: %v", err)
	}
	want := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	if err := os.Chtimes(wtPath, want, want); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	state, err := service.SessionWorktreeState(ctx, "mindfs", sess.Key)
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	for _, item := range state.Worktrees {
		if filepath.Clean(item.Path) != filepath.Clean(wtPath) {
			continue
		}
		got, err := time.Parse(time.RFC3339, item.LastActiveAt)
		if err != nil {
			t.Fatalf("last_active_at = %q 不是 RFC3339: %v", item.LastActiveAt, err)
		}
		if !got.Equal(want) {
			t.Fatalf("last_active_at = %s, want %s (branch %s)", got, want, branch)
		}
		return
	}
	t.Fatalf("快照里没有 worktree %s：%+v", wtPath, state.Worktrees)
}

// 复核回归：合并也要拒绝别人占用的 worktree，且拒绝时主线一个字节不动。
func TestMergeSessionWorktreeRefusesOtherOwner(t *testing.T) {
	ctx := context.Background()
	rootDir, wtPath, _ := setupWorktreeRepo(t)
	mustWriteFile(t, filepath.Join(wtPath, "feature.txt"), "feature\n")
	runUsecaseGit(t, wtPath, "add", "feature.txt")
	runUsecaseGit(t, wtPath, "commit", "-m", "feature")

	service, _, manager := newWorktreeTestService(t, rootDir)
	owner := createWorktreeSession(t, manager, "owner-B")
	if _, err := manager.SetWorkDir(ctx, owner.Key, wtPath); err != nil {
		t.Fatal(err)
	}
	actor := createWorktreeSession(t, manager, "actor-A")
	headBefore := strings.TrimSpace(runUsecaseGit(t, rootDir, "rev-parse", "HEAD"))

	_, _, err := service.ApplySessionWorktreeAction(ctx, SessionWorktreeActionInput{
		RootID: "mindfs", Key: actor.Key, Action: "merge", SourcePath: wtPath,
	})
	if err == nil || !strings.Contains(err.Error(), owner.Name) {
		t.Fatalf("合并他人占用的 worktree 应以占用者名拒绝，得到 %v", err)
	}
	headAfter := strings.TrimSpace(runUsecaseGit(t, rootDir, "rev-parse", "HEAD"))
	if headBefore != headAfter {
		t.Fatalf("拒绝合并后主 checkout 不该被改动：before=%s after=%s", headBefore, headAfter)
	}
}

func usecaseBranchExists(t *testing.T, rootDir, branch string) bool {
	t.Helper()
	cmd := exec.Command("git", "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	cmd.Dir = rootDir
	return cmd.Run() == nil
}

// 物理删除是「移除」的加码版本：目录 + 分支 + 归属元数据一起清，且分支即使未合并
// 也要删掉。这里必须看到「确认词不对就一个字节都不动」，否则误点会把分支连提交一起丢掉。
func TestPurgeSessionWorktreeRequiresExactConfirm(t *testing.T) {
	ctx := context.Background()
	rootDir, wtPath, branch := setupWorktreeRepo(t)
	mustWriteFile(t, filepath.Join(wtPath, "unmerged.txt"), "not in main\n")
	runUsecaseGit(t, wtPath, "add", "unmerged.txt")
	runUsecaseGit(t, wtPath, "commit", "-m", "unmerged work")

	service, _, manager := newWorktreeTestService(t, rootDir)
	sess := createWorktreeSession(t, manager, "purge-guard")
	if _, err := manager.SetWorkDir(ctx, sess.Key, wtPath); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		force   bool
		confirm string
	}{
		{name: "missing force", force: false, confirm: branch},
		{name: "wrong confirm", force: true, confirm: "not-the-branch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := service.ApplySessionWorktreeAction(ctx, SessionWorktreeActionInput{
				RootID: "mindfs", Key: sess.Key, Action: "delete", TargetPath: wtPath,
				Force: tc.force, Confirm: tc.confirm,
			})
			if err == nil {
				t.Fatalf("%s: 物理删除应被拒绝", tc.name)
			}
			if _, statErr := os.Stat(wtPath); statErr != nil {
				t.Fatalf("%s: 拒绝后目录必须还在：%v", tc.name, statErr)
			}
			if !usecaseBranchExists(t, rootDir, branch) {
				t.Fatalf("%s: 拒绝后分支必须还在", tc.name)
			}
		})
	}
}

func TestPurgeSessionWorktreeRemovesDirectoryBranchAndBinding(t *testing.T) {
	ctx := context.Background()
	rootDir, wtPath, branch := setupWorktreeRepo(t)
	mustWriteFile(t, filepath.Join(wtPath, "unmerged.txt"), "not in main\n")
	runUsecaseGit(t, wtPath, "add", "unmerged.txt")
	runUsecaseGit(t, wtPath, "commit", "-m", "unmerged work")

	service, _, manager := newWorktreeTestService(t, rootDir)
	sess := createWorktreeSession(t, manager, "purge-owner")
	if _, err := manager.SetWorkDir(ctx, sess.Key, wtPath); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.RecordRelatedWorktree(ctx, sess.Key, "mindfs", wtPath, branch, "head"); err != nil {
		t.Fatal(err)
	}

	if _, _, err := service.ApplySessionWorktreeAction(ctx, SessionWorktreeActionInput{
		RootID: "mindfs", Key: sess.Key, Action: "delete", TargetPath: wtPath,
		Force: true, Confirm: branch,
	}); err != nil {
		t.Fatalf("物理删除应成功：%v", err)
	}
	if _, statErr := os.Stat(wtPath); !os.IsNotExist(statErr) {
		t.Fatalf("物理删除后目录应移除：%v", statErr)
	}
	if usecaseBranchExists(t, rootDir, branch) {
		t.Fatalf("物理删除后分支 %q 应被强制删除（含未合并提交）", branch)
	}
	after, err := manager.Get(ctx, sess.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if sessionDirOf(after) == filepath.Clean(wtPath) {
		t.Fatalf("物理删除后会话 cwd 不能还指向已删目录：%q", sessionDirOf(after))
	}
	if after.RelatedWorktree != nil {
		t.Fatalf("物理删除后归属元数据应清空，得到 %+v", after.RelatedWorktree)
	}
}

// 物理删除不能绕过「别人的工作区」保护：别人占着时连确认词都不该有机会生效。
func TestPurgeSessionWorktreeRefusesOtherOwner(t *testing.T) {
	ctx := context.Background()
	rootDir, wtPath, branch := setupWorktreeRepo(t)
	service, _, manager := newWorktreeTestService(t, rootDir)
	owner := createWorktreeSession(t, manager, "purge-owner-B")
	if _, err := manager.SetWorkDir(ctx, owner.Key, wtPath); err != nil {
		t.Fatal(err)
	}
	actor := createWorktreeSession(t, manager, "purge-actor-A")

	_, _, err := service.ApplySessionWorktreeAction(ctx, SessionWorktreeActionInput{
		RootID: "mindfs", Key: actor.Key, Action: "delete", TargetPath: wtPath,
		Force: true, Confirm: branch,
	})
	if err == nil || !strings.Contains(err.Error(), owner.Name) {
		t.Fatalf("物理删除他人占用的 worktree 应拒绝，得到 %v", err)
	}
	if _, statErr := os.Stat(wtPath); statErr != nil {
		t.Fatalf("拒绝后目录必须还在：%v", statErr)
	}
	if !usecaseBranchExists(t, rootDir, branch) {
		t.Fatal("拒绝后分支必须还在")
	}
}

// cwd 已经在主 checkout、但 related_worktree 仍指向目标时，物理删除也必须摘掉归属，
// 否则下一次快照会把已经拆掉的目录重新列成「被该会话占用」。
func TestPurgeSessionWorktreeClearsMetadataWhenCwdIsElsewhere(t *testing.T) {
	ctx := context.Background()
	rootDir, wtPath, branch := setupWorktreeRepo(t)
	service, _, manager := newWorktreeTestService(t, rootDir)
	sess := createWorktreeSession(t, manager, "purge-related-only")
	if _, err := manager.SetWorkDir(ctx, sess.Key, rootDir); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.RecordRelatedWorktree(ctx, sess.Key, "mindfs", wtPath, branch, "head"); err != nil {
		t.Fatal(err)
	}

	if _, _, err := service.ApplySessionWorktreeAction(ctx, SessionWorktreeActionInput{
		RootID: "mindfs", Key: sess.Key, Action: "delete", TargetPath: wtPath,
		Force: true, Confirm: branch,
	}); err != nil {
		t.Fatalf("物理删除应成功：%v", err)
	}
	after, err := manager.Get(ctx, sess.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if after.RelatedWorktree != nil {
		t.Fatalf("物理删除后 related_worktree 必须清空，得到 %+v", after.RelatedWorktree)
	}
}
