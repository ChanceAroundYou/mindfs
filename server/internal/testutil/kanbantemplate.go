package testutil

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"

	_ "modernc.org/sqlite"
)

// staleTestFixtureMaxAge 是判定「已退出进程残留」的阈值：mtime 早于它的夹具目录会在
// 下一个测试进程启动时被回收。阈值远大于常规套件时长（kanban 慢包约 6.5min，go test
// 默认单二进制超时 10min），不会误扫仍在运行进程的模板目录；代价是残留目录要等阈值
// 之后才被回收——目标是止住无界累积，不是当次清零。
const staleTestFixtureMaxAge = 30 * time.Minute

// fixtureDirPrefixes 是本仓库测试进程创建共享夹具目录所用的 MkdirTemp 前缀
// （模板库根与 XDG 配置根）。只有这些前缀的目录才会被回收；其他工具的目录与
// 普通文件一律不碰。
var fixtureDirPrefixes = []string{"mindfs-kanban-template-", "mindfs-kanban-xdg-"}

// EnableKanbanTemplateDB 在本测试进程内用真实迁移生成一份空任务库模板，并把路径
// 写进 kanban.TestDBTemplateEnv：之后每个 NewTaskStore 在建新库时直接复制模板，
// 省掉逐例重跑整套 DDL 的 fsync。模板只在目标库不存在时使用，不改变迁移语义。
//
// 模板目录与用例落盘的任务库共用测试进程的临时根（kanban.TestTaskDBDirEnv），
// 所以清理这一个目录就覆盖本进程产生的全部任务库。返回的 cleanup 必须在
// m.Run() 返回、所有用例与 t.Cleanup 都结束之后调用：它恢复模板相关环境变量并
// 删除目录。包级生命周期应放在该包的 TestMain 中，而不是 init()——init 没有
// 进程退出前的清理时机，目录会留在系统临时目录里逐次累计。启用前先回收此前
// 异常退出进程遗留的模板目录（sweepStaleTestFixtureDirs），覆盖 panic、超时与
// kill 这些 cleanup 无法运行的路径。
func EnableKanbanTemplateDB() (func() error, error) {
	return enableKanbanTemplateDBAt(os.TempDir())
}

// enableKanbanTemplateDBAt 在 tmpRoot 下生成模板。生产路径传 os.TempDir()；回归测试
// 显式注入受控根目录——Windows 的 os.TempDir 不读 TMPDIR，无法靠环境变量改向。
func enableKanbanTemplateDBAt(tmpRoot string) (func() error, error) {
	if os.Getenv(kanban.TestDBTemplateEnv) != "" {
		return func() error { return nil }, nil
	}
	sweepStaleTestFixtureDirs(tmpRoot, staleTestFixtureMaxAge)
	prevDir, hadDir := os.LookupEnv(kanban.TestTaskDBDirEnv)
	prevTpl, hadTpl := os.LookupEnv(kanban.TestDBTemplateEnv)
	dir, err := os.MkdirTemp(tmpRoot, "mindfs-kanban-template-")
	if err != nil {
		return nil, err
	}
	restoreEnv := func() {
		if hadDir {
			_ = os.Setenv(kanban.TestTaskDBDirEnv, prevDir)
		} else {
			_ = os.Unsetenv(kanban.TestTaskDBDirEnv)
		}
		if hadTpl {
			_ = os.Setenv(kanban.TestDBTemplateEnv, prevTpl)
		} else {
			_ = os.Unsetenv(kanban.TestDBTemplateEnv)
		}
	}
	abort := func(err error) (func() error, error) {
		rmErr := removeAllWithin(dir, 60*time.Second)
		restoreEnv()
		if rmErr != nil {
			return nil, fmt.Errorf("%w (cleanup %s: %v)", err, dir, rmErr)
		}
		return nil, err
	}
	// 设备单库后任务库不再按 root 落盘：测试进程统一把库根指到临时目录，
	// taskDBPath 按 root 路径散列分文件，用例之间互不串数据。
	if err := os.Setenv(kanban.TestTaskDBDirEnv, dir); err != nil {
		return abort(err)
	}
	store, err := kanban.NewTaskStore(fs.NewRootInfo("root", "root", dir))
	if err != nil {
		return abort(err)
	}
	if err := store.Close(); err != nil {
		return abort(err)
	}
	tpl, err := findTaskDB(dir)
	if err != nil {
		return abort(err)
	}
	if err := checkpointIntoMain(tpl); err != nil {
		return abort(err)
	}
	unregister, err := kanban.RegisterMigratedTestDB(tpl)
	if err != nil {
		return abort(err)
	}
	if err := os.Setenv(kanban.TestDBTemplateEnv, tpl); err != nil {
		unregister()
		return abort(err)
	}
	var once sync.Once
	var cleanupErr error
	return func() error {
		once.Do(func() {
			unregister()
			// 先删目录再恢复环境变量：退出窗口里若有晚到写入，仍被限制在临时
			// 目录内由重试清掉，不会落到真实配置目录。大套件退出时几百上千个
			// 小库、个别用例的后台 goroutine 可能在 m.Run 返回后短暂继续落盘，
			// 窗口给足 60s，否则残留目录以 GB 计累积在 /var/tmp。
			cleanupErr = removeAllWithin(dir, 60*time.Second)
			restoreEnv()
		})
		return cleanupErr
	}, nil
}

// sweepStaleTestFixtureDirs 回收 root 下 mtime 早于 maxAge 的夹具残留目录：测试进程
// 被 panic、go test 超时或 kill 终止时 TestMain cleanup 不会运行，残留目录只能由
// 下一个进程回收。尽力而为——删不掉（如 Windows 句柄未释放）就跳过，下次进程启动
// 再试，绝不因残留目录让本次测试失败。并发回收安全：os.RemoveAll 对已消失的路径
// 返回 nil。kanban 侧同名逻辑是有意的双份（其测试文件不能 import testutil），
// 两份必须保持语义一致。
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
// 非空。与测试内 t.TempDir 失败即红不同，这里既清理干净又不把瞬时竞态变成偶发
// 失败。cleanup/abort 路径给 60s 大窗口；sweep 每目录只给 1s——残留目录来自已死
// 进程，句柄早已释放，首次通常即成功。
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

// findTaskDB 在模板目录里找任务库文件，避免把内部路径常量复制一份到测试工具里。
func findTaskDB(dir string) (string, error) {
	var found string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && d.Name() == "task-kanban.db" {
			found = p
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if found == "" {
		return "", os.ErrNotExist
	}
	return found, nil
}

// checkpointIntoMain 把 WAL 内容并回主库，保证模板只拷主文件即可自洽。默认回滚日志
// 模式下这是空操作；留作将来切 WAL 时的保险。
func checkpointIntoMain(path string) error {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return err
	}
	return nil
}
