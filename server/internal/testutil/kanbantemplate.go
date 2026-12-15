package testutil

import (
	"database/sql"
	"os"
	"path/filepath"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"

	_ "modernc.org/sqlite"
)

// EnableKanbanTemplateDB 在本测试进程内用真实迁移生成一份空任务库模板，并把路径
// 写进 kanban.TestDBTemplateEnv：之后每个 NewTaskStore 在建新库时直接复制模板，
// 省掉逐例重跑整套 DDL 的 fsync。模板只在目标库不存在时使用，不改变迁移语义。
func EnableKanbanTemplateDB() error {
	if os.Getenv(kanban.TestDBTemplateEnv) != "" {
		return nil
	}
	dir, err := os.MkdirTemp("", "mindfs-kanban-template-")
	if err != nil {
		return err
	}
	// 设备单库后任务库不再按 root 落盘：测试进程统一把库根指到临时目录，
	// taskDBPath 按 root 路径散列分文件，用例之间互不串数据。
	if err := os.Setenv(kanban.TestTaskDBDirEnv, dir); err != nil {
		return err
	}
	store, err := kanban.NewTaskStore(fs.NewRootInfo("root", "root", dir))
	if err != nil {
		return err
	}
	if err := store.Close(); err != nil {
		return err
	}
	tpl, err := findTaskDB(dir)
	if err != nil {
		return err
	}
	if err := checkpointIntoMain(tpl); err != nil {
		return err
	}
	return os.Setenv(kanban.TestDBTemplateEnv, tpl)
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
