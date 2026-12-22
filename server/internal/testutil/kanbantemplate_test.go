package testutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

// 模板目录是进程级共享的：启用一次后所有用例复制模板、并把临时任务库落在同一个
// 测试根下。cleanup 必须删掉整个根，否则重复跑测试会不断在系统临时目录里累计。
func TestEnableKanbanTemplateDBCleansUpSharedTemplateDir(t *testing.T) {
	type envSnapshot struct {
		val string
		ok  bool
	}
	keys := []string{kanban.TestDBTemplateEnv, kanban.TestTaskDBDirEnv}
	saved := make(map[string]envSnapshot, len(keys))
	for _, key := range keys {
		val, ok := os.LookupEnv(key)
		saved[key] = envSnapshot{val: val, ok: ok}
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for key, snap := range saved {
			if snap.ok {
				_ = os.Setenv(key, snap.val)
			} else {
				_ = os.Unsetenv(key)
			}
		}
	})

	for round := 0; round < 3; round++ {
		cleanup, err := EnableKanbanTemplateDB()
		if err != nil {
			t.Fatalf("round %d: enable: %v", round, err)
		}
		dir := os.Getenv(kanban.TestTaskDBDirEnv)
		tpl := os.Getenv(kanban.TestDBTemplateEnv)
		if dir == "" || tpl == "" {
			t.Fatalf("round %d: env not set: dir=%q tpl=%q", round, dir, tpl)
		}
		if !strings.HasPrefix(filepath.Base(dir), "mindfs-kanban-template-") {
			t.Fatalf("round %d: unexpected template dir %q", round, dir)
		}
		if !strings.HasPrefix(tpl, dir+string(os.PathSeparator)) {
			t.Fatalf("round %d: template %q not under dir %q", round, tpl, dir)
		}
		if _, err := os.Stat(tpl); err != nil {
			t.Fatalf("round %d: template db missing: %v", round, err)
		}

		// 模拟用例经模板新建任务库：它落在共享根下，应随同一个 cleanup 消失。
		rootPath := filepath.Join(t.TempDir(), "case-root")
		store, err := kanban.NewTaskStore(fs.NewRootInfo("case-root", "case-root", rootPath))
		if err != nil {
			t.Fatalf("round %d: new task store: %v", round, err)
		}
		if err := store.Close(); err != nil {
			t.Fatalf("round %d: close task store: %v", round, err)
		}
		if got := countFiles(t, dir); got < 2 {
			t.Fatalf("round %d: want template db plus case db under %s, got %d files", round, dir, got)
		}

		// 第二次启用共享已有模板：不新建目录，也不得删掉第一个启用者的目录。
		sharedCleanup, err := EnableKanbanTemplateDB()
		if err != nil {
			t.Fatalf("round %d: shared enable: %v", round, err)
		}
		if os.Getenv(kanban.TestTaskDBDirEnv) != dir || os.Getenv(kanban.TestDBTemplateEnv) != tpl {
			t.Fatalf("round %d: shared enable changed env", round)
		}
		if err := sharedCleanup(); err != nil {
			t.Fatalf("round %d: shared cleanup: %v", round, err)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("round %d: shared cleanup removed active template dir: %v", round, err)
		}

		if err := cleanup(); err != nil {
			t.Fatalf("round %d: cleanup: %v", round, err)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("round %d: template dir still exists after cleanup: %v", round, err)
		}
		for _, key := range keys {
			if _, ok := os.LookupEnv(key); ok {
				t.Fatalf("round %d: env %s not restored after cleanup", round, key)
			}
		}
		if err := cleanup(); err != nil {
			t.Fatalf("round %d: cleanup not idempotent: %v", round, err)
		}
	}
}

func countFiles(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			n++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	return n
}
