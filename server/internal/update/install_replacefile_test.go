package update

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// replaceFile 之前没有任何测试。Windows 便携布局的自替换就死在它最后一步：
// os.Remove(dst) 删不掉正在运行的映像。见
// docs/plans/2026-12-16-portable-windows-selfreplace.md。

// writeFile 复用 service_test.go 里的那份（同签名）。

func readAll(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读 %s: %v", path, err)
	}
	return string(b)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// blockUnlink 让 os.Remove(dst) 失败而 os.Rename 仍可用：把一个**非空目录**摆在 dst 上。
// Go 的 os.Remove 对目录会回退到 rmdir，非空目录的 rmdir 报 ENOTEMPTY，于是 unlink 那步
// 失败；rename 一个目录到别处是允许的。dst 上已有东西时先挪走 —— rename 目录盖不到文件上。
//
// 这是触发替身，不是 Windows 锁语义的复现：Windows 上失败原因是 access denied。
// 这里钉的是「unlink 失败时走回退、最终字节正确」这条分支本身。真正的护栏在 Windows 上：
// 用便携二进制跑 -update 指镜像，看 exe 是否真被换掉（见计划文档的验收节）。
func blockUnlink(t *testing.T, dst string) {
	t.Helper()
	blocker := dst + "-blocker"
	if err := os.MkdirAll(filepath.Join(blocker, "inner"), 0o755); err != nil {
		t.Fatalf("造替身目录: %v", err)
	}
	if _, err := os.Stat(dst); err == nil {
		hold := dst + "-hold"
		if err := os.RemoveAll(hold); err != nil {
			t.Fatalf("清掉 hold: %v", err)
		}
		if err := os.Rename(dst, hold); err != nil {
			t.Fatalf("把 dst 挪开: %v", err)
		}
	}
	if err := os.Rename(blocker, dst); err != nil {
		t.Fatalf("把替身挪到 dst: %v", err)
	}
}

// TestReplaceFileLandsExactBytesWithoutScratchFiles 是基线：普通文件替换后字节正确，
// 两个暂存名都不残留。回退分支在这条路径上不该被走到。
func TestReplaceFileLandsExactBytesWithoutScratchFiles(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	writeFile(t, src, "new bytes")
	writeFile(t, dst, "old bytes")

	if err := replaceFile(src, dst, 0o644); err != nil {
		t.Fatalf("replaceFile: %v", err)
	}
	if got := readAll(t, dst); got != "new bytes" {
		t.Errorf("dst = %q, want %q", got, "new bytes")
	}
	for _, scratch := range []string{dst + ".tmp", dst + ".old"} {
		if exists(scratch) {
			t.Errorf("%s 残留了", scratch)
		}
	}
}

func TestReplaceFileFallsBackToRenameAsideWhenUnlinkFails(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	writeFile(t, src, "new bytes")
	writeFile(t, dst, "old bytes")
	blockUnlink(t, dst)

	if err := replaceFile(src, dst, 0o644); err != nil {
		t.Fatalf("replaceFile 应走回退成功，实际报错: %v", err)
	}
	if got := readAll(t, dst); got != "new bytes" {
		t.Errorf("dst = %q, want %q", got, "new bytes")
	}
	// 回退把「替换前 dst 上的东西」整体挪到 `.old`，不删。Windows 上那就是旧 exe，
	// 是唯一能拿回来的回滚材料。替身是目录，所以这里只钉「挪过去了、没被删」。
	if !exists(dst + ".old") {
		t.Error("替换前的目标没有被挪到 .old")
	}
	if exists(dst + ".tmp") {
		t.Error(".tmp 残留了")
	}
}

// TestReplaceFileKeepsAtMostOneOldCopy 钉住 `.old` 不累积：第二次走到回退时，
// 上一次的 `.old` 被换掉而不是叠上去。
func TestReplaceFileKeepsAtMostOneOldCopy(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")

	for i, body := range []string{"first", "second"} {
		writeFile(t, src, body)
		blockUnlink(t, dst)
		if err := replaceFile(src, dst, 0o644); err != nil {
			t.Fatalf("第 %d 轮 replaceFile: %v", i+1, err)
		}
		if got := readAll(t, dst); got != body {
			t.Fatalf("第 %d 轮 dst = %q, want %q", i+1, got, body)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读目录: %v", err)
	}
	old := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".old") {
			old++
		}
	}
	if old != 1 {
		t.Errorf("`.old` 有 %d 个， want 1 个（不该累积）", old)
	}
}
