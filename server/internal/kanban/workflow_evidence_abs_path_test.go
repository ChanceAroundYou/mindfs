package kanban

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// G-ZM P1.1：证据门接受落在解析根内的绝对路径（#79 卡点）。
// 语义（2026-12-15 确认）：只认 completionWorkspaceRoot 解析出的根
// （节点工作树→任务工作树→项目根），绝对路径必须在该根内；符号链接
// 越界守卫与相对路径共用同一套。第四来源（同日拍板）：项目根
// `git worktree list` 列出的真实工作树也属于允许根，#79 的证据正写在
// 项目兄弟工作树里。越界与链接逃逸的判据不因第四来源放宽。

func absPathContract(path string) *CompletionContract {
	return &CompletionContract{Requirements: []CompletionRequirement{{
		ID: "artifact-exists", Label: "产物存在", Kind: CompletionKindFileExists, NodeID: "build", Path: path,
	}}}
}

func TestEvidenceGateAcceptsAbsolutePathWithinResolvedRoot(t *testing.T) {
	wt := t.TempDir()
	artifact := filepath.Join(wt, "out", "report.txt")
	if err := os.MkdirAll(filepath.Dir(artifact), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(artifact, []byte("done"), 0o644); err != nil {
		t.Fatalf("write artifact: %v", err)
	}
	f := newCompletionFixture(t, absPathContract(artifact))
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, wt)
	report := f.evaluate(t)
	if !report.Passed {
		item := completionItem(t, report, "artifact-exists")
		t.Fatalf("absolute path inside node worktree must pass: pass=%v detail=%q", item.Pass, item.Detail)
	}
}

func TestEvidenceGateRejectsAbsolutePathOutsideResolvedRoot(t *testing.T) {
	inside := t.TempDir()
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("x"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	f := newCompletionFixture(t, absPathContract(outsideFile))
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, inside)
	report := f.evaluate(t)
	if report.Passed {
		t.Fatalf("absolute path outside resolved root must fail, report=%+v", report)
	}
	item := completionItem(t, report, "artifact-exists")
	if item.Pass {
		t.Fatalf("outside absolute path passed: %+v", item)
	}
	if !strings.Contains(item.Detail, "工作区") && !strings.Contains(item.Detail, "工作树") && !strings.Contains(item.Detail, "越出") {
		t.Fatalf("detail %q should explain the path is outside the workspace", item.Detail)
	}
}

func TestEvidenceGateAbsolutePathSymlinkEscapeStillBlocked(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("x"), 0o644); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	link := filepath.Join(root, "linked")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	f := newCompletionFixture(t, absPathContract(filepath.Join(link, "secret.txt")))
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, root)
	report := f.evaluate(t)
	if report.Passed {
		t.Fatalf("symlink-escaped absolute path must not pass, report=%+v", report)
	}
}

// gitInDir 在 dir 里跑一条 git 命令，隔离用户/系统配置，让测试不依赖本机 git 设置。
func gitInDir(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=evidence", "GIT_AUTHOR_EMAIL=evidence@example.invalid",
		"GIT_COMMITTER_NAME=evidence", "GIT_COMMITTER_EMAIL=evidence@example.invalid",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// gitProjectWithWorktree 建一个带初始提交的 git 项目，再挂一个兄弟工作树，
// 返回 (项目根, 工作树路径)。工作树路径在项目根的兄弟目录，模拟 #79 的布局。
func gitProjectWithWorktree(t *testing.T) (string, string) {
	t.Helper()
	project := t.TempDir()
	gitInDir(t, project, "init", "-q")
	gitInDir(t, project, "commit", "-q", "--allow-empty", "-m", "init")
	worktree := filepath.Join(t.TempDir(), "s2-14-mann-generator-eval")
	gitInDir(t, project, "worktree", "add", "-q", "--detach", worktree)
	return project, worktree
}

func writeArtifact(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte("done"), 0o644); err != nil {
		t.Fatalf("write artifact: %v", err)
	}
}

// #79 的真实布局：节点没有记录工作树、任务也没有工作树，证据写在项目根的
// 兄弟工作树里 —— 第四来源（git worktree list）必须接住。
func TestEvidenceGateAcceptsAbsolutePathInProjectGitWorktree(t *testing.T) {
	project, worktree := gitProjectWithWorktree(t)
	artifact := filepath.Join(worktree, "worker-output", "report.md")
	writeArtifact(t, artifact)
	f := newCompletionFixtureAt(t, project, absPathContract(artifact))
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, "")
	report := f.evaluate(t)
	if !report.Passed {
		item := completionItem(t, report, "artifact-exists")
		t.Fatalf("absolute path inside project git worktree must pass: pass=%v detail=%q", item.Pass, item.Detail)
	}
	item := completionItem(t, report, "artifact-exists")
	if !strings.Contains(item.Detail, "项目工作树") {
		t.Fatalf("detail %q should name the matched project worktree", item.Detail)
	}
}

// 第四来源不放宽越界：项目是 git 仓库且挂了工作树，项目外的绝对路径仍被拒。
func TestEvidenceGateRejectsAbsolutePathOutsideProjectGitWorktrees(t *testing.T) {
	project, _ := gitProjectWithWorktree(t)
	outside := filepath.Join(t.TempDir(), "secret.txt")
	writeArtifact(t, outside)
	f := newCompletionFixtureAt(t, project, absPathContract(outside))
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, "")
	report := f.evaluate(t)
	if report.Passed {
		t.Fatalf("absolute path outside project worktrees must fail, report=%+v", report)
	}
}

// 第四来源不放宽链接守卫：工作树内的链接指向项目外，依旧不算证据。
func TestEvidenceGateSymlinkEscapeFromProjectWorktreeStillBlocked(t *testing.T) {
	project, worktree := gitProjectWithWorktree(t)
	outside := t.TempDir()
	writeArtifact(t, filepath.Join(outside, "secret.txt"))
	link := filepath.Join(worktree, "linked")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	f := newCompletionFixtureAt(t, project, absPathContract(filepath.Join(link, "secret.txt")))
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, "")
	report := f.evaluate(t)
	if report.Passed {
		t.Fatalf("symlink-escaped artifact inside project worktree must not pass, report=%+v", report)
	}
}
