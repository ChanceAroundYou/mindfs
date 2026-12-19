package testutil

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"

	_ "modernc.org/sqlite"
)

// EnableKanbanTemplateDB 在本测试进程内用真实迁移生成一份空任务库模板，并把路径
// 写进 kanban.TestDBTemplateEnv：之后每个 NewTaskStore 在建新库时直接复制模板，
// 省掉逐例重跑整套 DDL 的 fsync。模板只在目标库不存在时使用，不改变迁移语义。
//
// 模板目录与用例落盘的任务库共用测试进程的临时根（kanban.TestTaskDBDirEnv），
// 所以清理这一个目录就覆盖本进程产生的全部任务库。返回的 cleanup 必须在
// m.Run() 返回、所有用例与 t.Cleanup 都结束之后调用：它恢复模板相关环境变量并
// 删除目录。包级生命周期应放在该包的 TestMain 中，而不是 init()——init 没有
// 进程退出前的清理时机，目录会留在系统临时目录里逐次累计。
func EnableKanbanTemplateDB() (func() error, error) {
	if os.Getenv(kanban.TestDBTemplateEnv) != "" {
		return func() error { return nil }, nil
	}
	prevDir, hadDir := os.LookupEnv(kanban.TestTaskDBDirEnv)
	prevTpl, hadTpl := os.LookupEnv(kanban.TestDBTemplateEnv)
	dir, err := os.MkdirTemp("", "mindfs-kanban-template-")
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
		rmErr := removeAllWithRetry(dir)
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
	if err := os.Setenv(kanban.TestDBTemplateEnv, tpl); err != nil {
		return abort(err)
	}
	var once sync.Once
	var cleanupErr error
	return func() error {
		once.Do(func() {
			// 先删目录再恢复环境变量：退出窗口里若有晚到写入，仍被限制在临时
			// 目录内由重试清掉，不会落到真实配置目录。
			cleanupErr = removeAllWithRetry(dir)
			restoreEnv()
		})
		return cleanupErr
	}, nil
}

// removeAllWithRetry 容忍退出瞬间的短暂句柄释放或后台落盘竞态：Windows 上未及
// 关闭的句柄会拒绝删除，Linux 上刚返回的异步写也可能让目录非空。重试上限 2s，
// 与测试内 t.TempDir 失败即红不同，这里既清理干净又不把瞬时竞态变成偶发失败。
func removeAllWithRetry(dir string) error {
	var err error
	for i := 0; i < 100; i++ {
		if err = os.RemoveAll(dir); err == nil {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return err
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
