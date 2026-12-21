package kanban

import "fmt"

// retireAuxFlagColumns 退役任务行的 aux 徽标列（G-WTQ，kanban.TaskAuxFlags 删除）：
//
//   - aux_session_error 先折叠进 last_error —— 任务唯一错误字段（收尾失败、
//     worktree 冲突、会话被删的留痕都写这里），旧值不丢；
//   - ask_user_waiting / has_plan / has_todos / has_task 四个徽标位是事件流的
//     重复缓存：「等你回答」改由 pending_asks 派生，plan/todo/task 徽标随列
//     退役（会话行侧的同名徽标是另一张表，不受影响）。
//
// 为什么不留快照：删列不可逆，但唯一有信息量的错误文本已折叠进 last_error，
// 其余都是可再生的展示缓存 —— 按 dropColumnIfPresent 的口径，没有信息可丢
// 就不该让每台节点白占一份 VACUUM 副本。新库根本没有这些列，直接跳过。
//
// 与 drill 的分工：RunLegacyMigrationDrill 是显式的离线演练，对历史库
// （可能还带 aux 列）做只读审计，不动线上 schema；本函数只跑在线上 store
// 自己的迁移路径上。
func (s *TaskStore) retireAuxFlagColumns() error {
	const auxColumns = `"aux_ask_user_waiting", "aux_has_plan", "aux_has_todos", "aux_has_task", "aux_session_error"`
	var present int
	if err := s.db.QueryRow(
		fmt.Sprintf(`SELECT COUNT(*) FROM pragma_table_info('tasks') WHERE name IN (%s)`, auxColumns),
	).Scan(&present); err != nil {
		return err
	}
	if present == 0 {
		return nil
	}
	var hasLegacyError int
	if err := s.db.QueryRow(
		`SELECT COUNT(*) FROM pragma_table_info('tasks') WHERE name = 'aux_session_error'`,
	).Scan(&hasLegacyError); err != nil {
		return err
	}
	if hasLegacyError > 0 {
		if _, err := s.db.Exec(`UPDATE tasks SET last_error = aux_session_error
			WHERE TRIM(last_error) = '' AND TRIM(aux_session_error) != ''`); err != nil {
			return fmt.Errorf("kanban: fold aux_session_error into last_error: %w", err)
		}
	}
	for _, column := range []string{
		"aux_ask_user_waiting", "aux_has_plan", "aux_has_todos", "aux_has_task", "aux_session_error",
	} {
		var n int
		if err := s.db.QueryRow(
			fmt.Sprintf(`SELECT COUNT(*) FROM pragma_table_info('tasks') WHERE name = %q`, column),
		).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		if _, err := s.db.Exec(fmt.Sprintf(`ALTER TABLE tasks DROP COLUMN %q`, column)); err != nil {
			return fmt.Errorf("kanban: drop tasks.%s: %w", column, err)
		}
	}
	return nil
}
