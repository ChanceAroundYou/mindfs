package kanban

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// G-ZM P1.1：证据门接受落在解析根内的绝对路径（#79 卡点）。
// 语义（2026-12-15 确认）：只认 completionWorkspaceRoot 解析出的根
// （节点工作树→任务工作树→项目根），绝对路径必须在该根内；符号链接
// 越界守卫与相对路径共用同一套。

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
	f.addAttempt(t, "build", NodeRunSuccess, map[string]any{"outcome": "done"}, wt)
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
	f.addAttempt(t, "build", NodeRunSuccess, map[string]any{"outcome": "done"}, inside)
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
	f.addAttempt(t, "build", NodeRunSuccess, map[string]any{"outcome": "done"}, root)
	report := f.evaluate(t)
	if report.Passed {
		t.Fatalf("symlink-escaped absolute path must not pass, report=%+v", report)
	}
}
