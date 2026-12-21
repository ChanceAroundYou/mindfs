package testutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

// 回归（G-WTQ）：测试进程异常退出时共享模板目录泄漏到系统临时目录。两条泄漏路径：
//  1. 用例 panic（经 m.Run 原样 re-panic 击穿测试进程）、go test 超时或进程被杀 →
//     TestMain 的 cleanup 没有机会运行 → 下一个测试进程启动时按阈值回收残留目录
//     （sweepStaleTestFixtureDirs，见 TestSweepStaleTestFixtureDirsReclaimsOnlyStaleDirs）。
//  2. 正常退出 → TestMain cleanup 删目录；本文件的 At 变体用注入根目录验证同一生命周期，
//     导出路径的三_round 生命周期由 TestEnableKanbanTemplateDBCleansUpSharedTemplateDir 覆盖。
//
// 回收不得触碰无关目录、带前缀的普通文件，也不得触碰仍在运行进程的模板目录（mtime 新鲜）。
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

func TestEnableKanbanTemplateDBAtSweepsStaleDirsAndCleansUp(t *testing.T) {
	t.Setenv(kanban.TestDBTemplateEnv, "")
	t.Setenv(kanban.TestTaskDBDirEnv, "")
	probe := t.TempDir()
	staleTemplate := plantFixtureDir(t, probe, "mindfs-kanban-template-stale", 2*staleTestFixtureMaxAge)
	unrelated := plantFixtureDir(t, probe, "other-tool-stale", 2*staleTestFixtureMaxAge)

	cleanup, err := enableKanbanTemplateDBAt(probe)
	if err != nil {
		t.Fatalf("enable template: %v", err)
	}
	t.Cleanup(func() { _ = cleanup() })

	dir := os.Getenv(kanban.TestTaskDBDirEnv)
	if !strings.HasPrefix(filepath.Base(dir), "mindfs-kanban-template-") || filepath.Dir(dir) != probe {
		t.Fatalf("template dir %q is not directly under probe %q", dir, probe)
	}
	if _, err := os.Stat(staleTemplate); !os.IsNotExist(err) {
		t.Fatalf("stale template dir survived enable: %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("unrelated dir must be untouched by enable: %v", err)
	}

	// 模拟用例把任务库落到共享根下，再按 TestMain 的方式收尾。
	store, err := kanban.NewTaskStore(fs.NewRootInfo("case-root", "case-root", filepath.Join(probe, "case-root")))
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
	if got := os.Getenv(kanban.TestTaskDBDirEnv); got != "" {
		t.Fatalf("TestTaskDBDirEnv not restored to previous value: %q", got)
	}
	if got := os.Getenv(kanban.TestDBTemplateEnv); got != "" {
		t.Fatalf("TestDBTemplateEnv not restored to previous value: %q", got)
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