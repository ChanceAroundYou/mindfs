package api

import "mindfs/server/internal/testutil"

// 本包大量用例经 kanban 建临时任务库；进程启动时用真实迁移生成一次模板，
// 之后每例复制模板，省掉重复的 schema 建库开销（迁移语义由 kanban 专测覆盖）。
func init() {
	if err := testutil.EnableKanbanTemplateDB(); err != nil {
		panic("enable kanban test db template: " + err.Error())
	}
}
