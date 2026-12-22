package api

import (
	"fmt"
	"os"
	"testing"

	"mindfs/server/internal/testutil"
)

// 本包大量用例经 kanban 建临时任务库；进程启动时用真实迁移生成一次模板，
// 之后每例复制模板，省掉重复的 schema 建库开销（迁移语义由 kanban 专测覆盖）。
// 模板目录和用例落盘的任务库共用一个临时根，所以放在 TestMain 里等全部用例
// 与 t.Cleanup 结束后再统一删除，不在 init() 里泄漏到系统临时目录。
func TestMain(m *testing.M) {
	cleanup, err := testutil.EnableKanbanTemplateDB()
	if err != nil {
		panic("enable kanban test db template: " + err.Error())
	}
	code := m.Run()
	if err := cleanup(); err != nil {
		fmt.Fprintln(os.Stderr, "cleanup kanban test db template:", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}
