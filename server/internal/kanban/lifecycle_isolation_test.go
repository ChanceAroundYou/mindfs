package kanban

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// T0 隔离基线（G-WTQ，docs/plans/2026-12-23-task-lifecycle.md）。
//
// 旧库副本迁移演练只碰显式传入的路径。本文件把三条隔离要求钉成可执行断言：
// 源库只读、生产路径不被写入、重复执行不留新残留；同时核对夹具本身确实落在
// 隔离出来的临时根 / XDG 配置根之下，并在用例结束前关闭 DB 与后台协程。
// 隔离设施全部复用既有的 buildLegacyMigrationFixture、trap 目录与 TestMain 的
// XDG 重定向，不新增生产隔离机制。

// lcIsolationSnapshot 返回 root 下的条目集合：相对路径 → "dir" 或文件字节数。
// 记目录是为了把「演练顺手建了个空目录」也算成残留；只记文件会漏掉这种情况。
func lcIsolationSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			out[rel] = "dir"
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}
		out[rel] = strconv.FormatInt(info.Size(), 10)
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	if out == nil {
		out = map[string]string{}
	}
	return out
}

func lcIsolationAssertSameSnapshot(t *testing.T, what string, before, after map[string]string) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("%s 条目数变化: before=%v after=%v", what, before, after)
	}
	for rel, size := range before {
		got, ok := after[rel]
		if !ok {
			t.Fatalf("%s 丢了条目 %s: before=%v after=%v", what, rel, before, after)
		}
		if got != size {
			t.Fatalf("%s 条目 %s 大小从 %s 变成 %s", what, rel, size, got)
		}
	}
}

// TestLCIsolation 逐条核对迁移演练的隔离边界。
func TestLCIsolation(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	tempRoot := filepath.Clean(os.TempDir())

	// 副本只读：演练全程以 mode=ro 打开源库，源目录与源库内容零变化。
	t.Run("source-copy-readonly", func(t *testing.T) {
		ctx := context.Background()
		fx := buildLegacyMigrationFixture(t, now)
		sourceDir := filepath.Dir(fx.TaskDBPath)
		before := lcIsolationSnapshot(t, sourceDir)

		dsn, err := legacyReadOnlySQLiteDSN(fx.TaskDBPath)
		if err != nil {
			t.Fatalf("只读 DSN: %v", err)
		}
		if !strings.HasPrefix(dsn, "file:") || !strings.Contains(dsn, "mode=ro") {
			t.Fatalf("源库 DSN 不是只读: %q", dsn)
		}
		ro, err := legacyOpenSQLiteReadOnly(fx.TaskDBPath)
		if err != nil {
			t.Fatalf("打开只读源库: %v", err)
		}
		if _, err := ro.Exec(`CREATE TABLE lc_isolation_should_fail (id INTEGER)`); err == nil {
			ro.Close()
			t.Fatal("只读源库连接接受了写入")
		}
		if err := ro.Close(); err != nil {
			t.Fatalf("关闭只读源库: %v", err)
		}

		workDir := filepath.Join(t.TempDir(), "drill-work")
		report, err := RunLegacyMigrationDrill(ctx, LegacyMigrationDrillOptions{
			HistoricalTaskDBPath:     fx.TaskDBPath,
			HistoricalApprovalDBPath: fx.ApprovalDBPath,
			WorkDir:                  workDir,
			Now:                      now,
		})
		if err != nil {
			t.Fatalf("RunLegacyMigrationDrill: %v", err)
		}
		if !report.SourceUnchanged {
			t.Fatalf("演练后源库被判为已变更: %+v", report)
		}
		if report.TaskSourceSHA256Before == "" || report.TaskSourceSHA256Before != report.TaskSourceSHA256After {
			t.Fatalf("任务源库哈希变化: before=%q after=%q", report.TaskSourceSHA256Before, report.TaskSourceSHA256After)
		}
		if report.ApprovalSourceSHA256Before == "" ||
			report.ApprovalSourceSHA256Before != report.ApprovalSourceSHA256After {
			t.Fatalf("审批源库哈希变化: before=%q after=%q",
				report.ApprovalSourceSHA256Before, report.ApprovalSourceSHA256After)
		}
		// 只读连接不得在源库旁建 -wal/-shm，副本也不得落回源目录。
		lcIsolationAssertSameSnapshot(t, "源目录", before, lcIsolationSnapshot(t, sourceDir))

		sourceDB := openLegacyMigrationTestDB(t, fx.TaskDBPath)
		for _, table := range []string{"message_queue", "pending_asks", "runflow_nodes", "legacy_migration_map"} {
			if legacyTableExists(ctx, sourceDB, table) {
				t.Fatalf("源库出现了迁移产物表 %s", table)
			}
		}
		for _, path := range []string{report.TaskSourcePath, report.TaskWorkPath, report.TaskBackupPath} {
			if !lcIsolationWithin(path, tempRoot) {
				t.Fatalf("演练路径 %s 不在测试临时根 %s 之下", path, tempRoot)
			}
		}
	})

	// 生产路径保护：任务库目录、HOME、XDG 数据目录都被改向，演练不得写入其中任何一个。
	t.Run("production-path-protected", func(t *testing.T) {
		ctx := context.Background()
		fx := buildLegacyMigrationFixture(t, now)
		root := t.TempDir()
		trapDir := filepath.Join(root, "production-task-db")
		if err := os.MkdirAll(trapDir, 0o755); err != nil {
			t.Fatalf("建 trap 目录: %v", err)
		}
		t.Setenv(TestTaskDBDirEnv, trapDir)
		t.Setenv("HOME", filepath.Join(root, "home"))
		t.Setenv("XDG_DATA_HOME", filepath.Join(root, "xdg-data"))
		configBefore := lcIsolationSnapshot(t, kanbanTestConfigHome)

		workDir := filepath.Join(root, "drill-work")
		opts := LegacyMigrationDrillOptions{
			HistoricalTaskDBPath:     fx.TaskDBPath,
			HistoricalApprovalDBPath: fx.ApprovalDBPath,
			WorkDir:                  workDir,
			Now:                      now,
		}
		if _, err := RunLegacyMigrationDrill(ctx, opts); err != nil {
			t.Fatalf("RunLegacyMigrationDrill: %v", err)
		}
		legacyMigrationAssertNoTrapWrites(t, trapDir)
		lcIsolationAssertSameSnapshot(t, "XDG 配置根", configBefore, lcIsolationSnapshot(t, kanbanTestConfigHome))

		// 源库所在目录不能被当成工作目录：拒绝发生在 MkdirAll 之前，源目录不留痕。
		sourceDir := filepath.Dir(fx.TaskDBPath)
		before := lcIsolationSnapshot(t, sourceDir)
		badOpts := opts
		badOpts.WorkDir = sourceDir
		if _, err := RunLegacyMigrationDrill(ctx, badOpts); err == nil ||
			!strings.Contains(err.Error(), "must be outside work dir") {
			t.Fatalf("工作目录包含源库应被拒绝: %v", err)
		}
		lcIsolationAssertSameSnapshot(t, "被拒后源目录", before, lcIsolationSnapshot(t, sourceDir))
		legacyMigrationAssertNoTrapWrites(t, trapDir)
	})

	// 重复执行：同一工作目录再跑一次不产生新条目，迁移前备份不被覆盖，投影一致。
	t.Run("repeat-run-leaves-no-new-residue", func(t *testing.T) {
		ctx := context.Background()
		fx := buildLegacyMigrationFixture(t, now)
		workDir := filepath.Join(t.TempDir(), "drill-work")
		opts := LegacyMigrationDrillOptions{
			HistoricalTaskDBPath:     fx.TaskDBPath,
			HistoricalApprovalDBPath: fx.ApprovalDBPath,
			WorkDir:                  workDir,
			Now:                      now,
		}
		first, err := RunLegacyMigrationDrill(ctx, opts)
		if err != nil {
			t.Fatalf("第一轮演练: %v", err)
		}
		wantEntries := map[string]string{
			legacyDrillSourceMarkerFile:    "file",
			"task-kanban.backup.db":        "file",
			"task-kanban.migrated.db":      "file",
			"action-approvals.backup.db":   "file",
			"action-approvals.migrated.db": "file",
		}
		afterFirst := lcIsolationSnapshot(t, workDir)
		if len(afterFirst) != len(wantEntries) {
			t.Fatalf("工作目录条目 = %v, want %v", afterFirst, wantEntries)
		}
		for rel := range wantEntries {
			if _, ok := afterFirst[rel]; !ok {
				t.Fatalf("工作目录缺 %s: %v", rel, afterFirst)
			}
		}
		backupHash, err := legacyFileSHA256(first.TaskBackupPath)
		if err != nil {
			t.Fatalf("备份哈希: %v", err)
		}

		second, err := RunLegacyMigrationDrill(ctx, opts)
		if err != nil {
			t.Fatalf("第二轮演练: %v", err)
		}
		lcIsolationAssertSameSnapshot(t, "工作目录", afterFirst, lcIsolationSnapshot(t, workDir))
		if got, err := legacyFileSHA256(second.TaskBackupPath); err != nil || got != backupHash {
			t.Fatalf("迁移前备份被第二轮改写: %q != %q (err=%v)", got, backupHash, err)
		}
		if !sameIntMap(first.AfterCounts, second.AfterCounts) {
			t.Fatalf("两轮投影不一致:\nfirst=%v\nsecond=%v", first.AfterCounts, second.AfterCounts)
		}
		if first.QuestionCounts != second.QuestionCounts || first.ApprovalCounts != second.ApprovalCounts {
			t.Fatalf("两轮提问/审批计数不一致:\nfirst=%+v %+v\nsecond=%+v %+v",
				first.QuestionCounts, first.ApprovalCounts, second.QuestionCounts, second.ApprovalCounts)
		}
		if !second.SourceUnchanged {
			t.Fatalf("第二轮后源库被判为已变更: %+v", second)
		}
	})

	// 夹具释放前收尾：DB 关闭、不留 sidecar、不残留后台协程。
	t.Run("drill-closes-dbs-before-fixture-release", func(t *testing.T) {
		ctx := context.Background()
		fx := buildLegacyMigrationFixture(t, now)
		baseline := runtime.NumGoroutine()
		report, err := RunLegacyMigrationDrill(ctx, LegacyMigrationDrillOptions{
			HistoricalTaskDBPath:     fx.TaskDBPath,
			HistoricalApprovalDBPath: fx.ApprovalDBPath,
			WorkDir:                  filepath.Join(t.TempDir(), "drill-work"),
			Now:                      now,
		})
		if err != nil {
			t.Fatalf("RunLegacyMigrationDrill: %v", err)
		}
		waitForCondition(t, func() bool { return runtime.NumGoroutine() <= baseline })
		for _, path := range []string{
			report.TaskWorkPath, report.TaskBackupPath,
			report.ApprovalWorkPath, report.ApprovalBackupPath,
		} {
			for _, suffix := range []string{"-wal", "-shm", "-journal"} {
				if _, err := os.Lstat(path + suffix); err == nil {
					t.Fatalf("数据库 %s 关闭后仍留 %s", path, suffix)
				} else if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("stat %s: %v", path+suffix, err)
				}
			}
		}
	})
}

// lcIsolationWithin 判断 path 是否落在 root 之内（含 root 自身）。
func lcIsolationWithin(path, root string) bool {
	rel, err := filepath.Rel(root, filepath.Clean(path))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

func sameIntMap(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
