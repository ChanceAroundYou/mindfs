package kanban

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// TaskIDForSession 反查绑定了该会话的任务。
//
// TaskIDForMainSession 只看 tasks.main_session_key，覆盖不了节点会话与委派会话：
// 一轮工作流跑在独立会话里（workflow_runs.session_key / workflow_node_runs 的
// session_key），Agent 也可能在别的会话里替任务干活（task_activities.session_key）。
// 会话回合结算（turn_settled）要覆盖「任务绑定的任何会话」，所以反查必须走全这
// 四条绑定，而不是只认主会话。
//
// 顺序即优先级：主会话 → 本轮 Run 的共享会话 → 节点会话 → 活动行。多条命中时
// 取新建时间最晚的那条（最可能是这一轮真正的归属）。找不到返回空串，不报错。
//
// G-ZL 设备单库：第一条带 root_id 条件（main_session_key 理论上可被另一 root
// 的同名 key 撞）。其余三条的 session_key 在库内事实唯一（时间戳+随机后缀、
// 不跨设备复用），且命中的 task_id 必属其会话所在 root 的任务，裸查不串 root；
// 若未来 session key 命名改成可碰撞的形式，这三条要一起补 root 条件。
func (s *TaskStore) TaskIDForSession(ctx context.Context, sessionKey string) (string, error) {
	if s == nil {
		return "", nil
	}
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return "", nil
	}
	type lookup struct {
		query string
		args  []any
	}
	lookups := []lookup{
		{`SELECT id FROM tasks WHERE main_session_key = ? AND root_id = ? LIMIT 1`,
			[]any{sessionKey, strings.TrimSpace(s.root.ID)}},
		{`SELECT task_id FROM workflow_runs WHERE session_key = ? ORDER BY created_at DESC LIMIT 1`,
			[]any{sessionKey}},
		{`SELECT r.task_id FROM workflow_node_runs n JOIN workflow_runs r ON r.id = n.run_id
		 WHERE n.session_key = ? ORDER BY n.created_at DESC LIMIT 1`,
			[]any{sessionKey}},
		{`SELECT task_id FROM task_activities WHERE session_key = ? ORDER BY created_at DESC LIMIT 1`,
			[]any{sessionKey}},
		// Router 会话排在最后：它是调度者不是执行者，反查到任务就够了，执行侧还有
		// 绑定就以执行侧为准。漏掉它会让「主会话被删、执行侧绑定清空、只剩 Router
		// 会话」的任务反查为空 —— 回合结算据此调的 ResumeBlockedWorktreeFinish 就
		// 永远续不上被 finish_teardown_failed 挡住的收尾，用户只看到「任务已解绑」。
		{`SELECT owner_id FROM router_sessions WHERE scope = ? AND session_key = ? ORDER BY updated_at DESC LIMIT 1`,
			[]any{string(RouterScopeTask), sessionKey}},
	}
	for _, lk := range lookups {
		var taskID string
		err := s.db.QueryRowContext(ctx, lk.query, lk.args...).Scan(&taskID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", err
		}
		if taskID = strings.TrimSpace(taskID); taskID != "" {
			return taskID, nil
		}
	}
	return "", nil
}
