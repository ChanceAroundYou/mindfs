package kanban

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// 回归（G-WTQ）：测试进程异常退出（用例 panic 经 m.Run 击穿、go test 超时、进程被杀）
// 时 TestMain 的 cleanup 不会运行，模板目录残留系统临时目录；下一个测试进程启动时
// 按阈值回收（setupTestDBTemplateAt → sweepStaleTestFixtureDirs）。回收只认夹具前缀，
// 不触碰无关目录、普通文件与 mtime 新鲜（仍在运行进程）的模板目录。
// 与 testutil 的回收逻辑是有意的双份：kanban 测试文件不能 import testutil（其反向依赖
// kanban），两份必须保持语义一致。

// staleTestFixtureMaxAge 是判定「已退出进程残留」的阈值：mtime 早于它的夹具目录会在
// 下一个测试进程启动时被回收。阈值远大于常规套件时长（本包约 6.5min，go test 默认
// 单二进制超时 10min），不会误扫仍在运行进程的模板目录；代价是残留目录要等阈值之后
// 才被回收——目标是止住无界累积，不是当次清零。与 testutil 侧同值。
const staleTestFixtureMaxAge = 30 * time.Minute

// fixtureDirPrefixes 是本仓库测试进程创建共享夹具目录所用的 MkdirTemp 前缀
// （模板库根与 XDG 配置根）。只有这些前缀的目录才会被回收；其他工具的目录与
// 普通文件一律不碰。与 testutil 侧同值。
var fixtureDirPrefixes = []string{"mindfs-kanban-template-", "mindfs-kanban-xdg-"}

// sweepStaleTestFixtureDirs 回收 root 下 mtime 早于 maxAge 的夹具残留目录：测试进程
// 被 panic、go test 超时或 kill 终止时 TestMain cleanup 不会运行，残留目录只能由
// 下一个进程回收。尽力而为——删不掉（如 Windows 句柄未释放）就跳过，下次进程启动
// 再试，绝不因残留目录让本次测试失败。并发回收安全：os.RemoveAll 对已消失的路径
// 返回 nil。
func sweepStaleTestFixtureDirs(root string, maxAge time.Duration) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, entry := range entries {
		if !entry.IsDir() || !hasTestFixturePrefix(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = removeAllWithin(filepath.Join(root, entry.Name()), time.Second)
	}
}

func hasTestFixturePrefix(name string) bool {
	for _, prefix := range fixtureDirPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// removeAllWithin 在 window 内重试删除目录。容忍退出瞬间的短暂句柄释放或后台落盘
// 竞态：Windows 上未及关闭的句柄会拒绝删除，Linux 上刚返回的异步写也可能让目录
// 非空。cleanup 路径给 60s 大窗口；sweep 每目录只给 1s——残留目录来自已死进程，
// 句柄早已释放，首次通常即成功。
func removeAllWithin(dir string, window time.Duration) error {
	deadline := time.Now().Add(window)
	var err error
	for {
		if err = os.RemoveAll(dir); err == nil {
			return nil
		}
		if !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestSweepStaleTestFixtureDirsReclaimsOnlyStaleDirs(t *testing.T) {
	root := t.TempDir()
	staleTemplate := plantFixtureDir(t, root, "mindfs-kanban-template-stale", 2*staleTestFixtureMaxAge)
	staleXDG := plantFixtureDir(t, root, "mindfs-kanban-xdg-stale", 2*staleTestFixtureMaxAge)
	freshTemplate := plantFixtureDir(t, root, "mindfs-kanban-template-fresh", 0)
	unrelated := plantFixtureDir(t, root, "other-tool-stale", 2*staleTestFixtureMaxAge)
	prefixedFile := filepath.Join(root, "mindfs-kanban-template-notadir")
	if err := os.WriteFile(prefixedFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * staleTestFixtureMaxAge)
	if err := os.Chtimes(prefixedFile, old, old); err != nil {
		t.Fatal(err)
	}

	sweepStaleTestFixtureDirs(root, staleTestFixtureMaxAge)

	for _, dir := range []string{staleTemplate, staleXDG} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("stale fixture dir %s survived sweep (err=%v)", dir, err)
		}
	}
	for _, dir := range []string{freshTemplate, unrelated} {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("dir %s must survive sweep: %v", dir, err)
		}
	}
	if _, err := os.Stat(prefixedFile); err != nil {
		t.Errorf("non-directory entry with fixture prefix must be untouched: %v", err)
	}
}

func TestSetupTestDBTemplateAtSweepsStaleDirsAndCleansUp(t *testing.T) {
	t.Setenv(TestDBTemplateEnv, "")
	t.Setenv(TestTaskDBDirEnv, "")
	probe := t.TempDir()
	staleTemplate := plantFixtureDir(t, probe, "mindfs-kanban-template-stale", 2*staleTestFixtureMaxAge)
	unrelated := plantFixtureDir(t, probe, "other-tool-stale", 2*staleTestFixtureMaxAge)

	cleanup, err := setupTestDBTemplateAt(probe)
	if err != nil {
		t.Fatalf("setup template: %v", err)
	}
	t.Cleanup(func() { _ = cleanup() })

	dir := os.Getenv(TestTaskDBDirEnv)
	if !strings.HasPrefix(filepath.Base(dir), "mindfs-kanban-template-") || filepath.Dir(dir) != probe {
		t.Fatalf("template dir %q is not directly under probe %q", dir, probe)
	}
	if _, err := os.Stat(staleTemplate); !os.IsNotExist(err) {
		t.Fatalf("stale template dir survived setup: %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("unrelated dir must be untouched by setup: %v", err)
	}
	tpl := os.Getenv(TestDBTemplateEnv)
	if !strings.HasPrefix(tpl, dir+string(os.PathSeparator)) {
		t.Fatalf("template db %q is not under template dir %q", tpl, dir)
	}

	store, err := NewTaskStore(fs.NewRootInfo("case-root", "case-root", filepath.Join(probe, "case-root")))
	if err != nil {
		t.Fatalf("new task store: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close task store: %v", err)
	}
	if err := cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("template dir survived cleanup: %v", err)
	}
	if got := os.Getenv(TestTaskDBDirEnv); got != "" {
		t.Fatalf("TestTaskDBDirEnv not restored: %q", got)
	}
	if got := os.Getenv(TestDBTemplateEnv); got != "" {
		t.Fatalf("TestDBTemplateEnv not restored: %q", got)
	}
}

// plantFixtureDir 在 root 下建一个夹具前缀目录并把 mtime 回拨 age，模拟进程退出后
// 留下的残留目录；age<=0 保留当前 mtime，模拟仍在运行进程的模板目录。
func plantFixtureDir(t *testing.T, root, name string, age time.Duration) string {
	t.Helper()
	dir := filepath.Join(root, name)
	inner := filepath.Join(dir, "task-kanban-0000000000000000")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inner, "task-kanban.db"), []byte("db"), 0o644); err != nil {
		t.Fatal(err)
	}
	if age > 0 {
		mtime := time.Now().Add(-age)
		if err := os.Chtimes(dir, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}