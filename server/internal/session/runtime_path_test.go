package session

import (
	"os"
	"path/filepath"
	"testing"
)

// 普通聊天会话（无 TaskID、Source 不是 worktree）在某个工作树里写文件后，watcher 会记下
// RelatedWorktree。只要那个路径仍是活的 linked worktree，它就是会话此刻干活的目录 ——
// 状态面板必须显示它，不能回落到主 checkout。会话 1795791170 就是这样：Codex 线程 cwd
// 仍是主 checkout，但工具调用显式在 .worktree 下提交。
func TestRuntimeRootPathTrustsLiveRelatedWorktreeForPlainChat(t *testing.T) {
	dir := t.TempDir()
	// linked worktree 的 .git 是文件（gitdir: ...），主 checkout 的 .git 是目录。
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /elsewhere/.git/worktrees/x\n"), 0o644); err != nil {
		t.Fatalf("write .git: %v", err)
	}
	sess := &Session{RelatedWorktree: &RelatedWorktree{Path: dir}}
	if got := RuntimeRootPath(sess); got != filepath.Clean(dir) {
		t.Fatalf("RuntimeRootPath = %q, want %q", got, filepath.Clean(dir))
	}
}

// 普通目录（没有 .git，或 .git 是目录 = 主 checkout）不是工作树，维持旧口径返回空。
func TestRuntimeRootPathIgnoresPlainDirectoryForPlainChat(t *testing.T) {
	plain := t.TempDir()
	if got := RuntimeRootPath(&Session{RelatedWorktree: &RelatedWorktree{Path: plain}}); got != "" {
		t.Fatalf("plain dir RuntimeRootPath = %q, want empty", got)
	}
	mainCheckout := t.TempDir()
	if err := os.MkdirAll(filepath.Join(mainCheckout, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	if got := RuntimeRootPath(&Session{RelatedWorktree: &RelatedWorktree{Path: mainCheckout}}); got != "" {
		t.Fatalf("main checkout RuntimeRootPath = %q, want empty", got)
	}
}

// 绑了任务 / 来源是 worktree 的会话保留旧回退：路径此刻不存在也认 RelatedWorktree，
// 巡检才能据此报「目录已删」。
func TestRuntimeRootPathKeepsTaskFallbackForMissingDir(t *testing.T) {
	gone := "/nonexistent/mindfs-worktree"
	sess := &Session{TaskID: "task-1", RelatedWorktree: &RelatedWorktree{Path: gone}}
	if got := RuntimeRootPath(sess); got != gone {
		t.Fatalf("RuntimeRootPath = %q, want %q", got, gone)
	}
	sess = &Session{Source: "worktree", RelatedWorktree: &RelatedWorktree{Path: gone}}
	if got := RuntimeRootPath(sess); got != gone {
		t.Fatalf("worktree source RuntimeRootPath = %q, want %q", got, gone)
	}
}

func TestRuntimeRootPathPrefersWorkDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /elsewhere\n"), 0o644); err != nil {
		t.Fatalf("write .git: %v", err)
	}
	sess := &Session{WorkDir: "/chosen/dir", RelatedWorktree: &RelatedWorktree{Path: dir}}
	if got := RuntimeRootPath(sess); got != "/chosen/dir" {
		t.Fatalf("RuntimeRootPath = %q, want /chosen/dir", got)
	}
}
