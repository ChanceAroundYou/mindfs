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
// 一轮工作流跑在独立会话里（runflows.session_key / runflow_nodes 的
// session_key），Agent 也可能在别的会话里替任务干活。会话回合结算（turn_settled）
// 要覆盖「任务绑定的任何会话」，所以反查必须走全这几条绑定，而不是只认主会话。
//
// 顺序即优先级：主会话 → 本轮 Run 的共享会话 → 节点会话 → 提问待办（pending_asks，
// 新运行时的会话绑定：会话里发过 ask_user 就归属该任务）→ 活动行（仅存量库的
// 迁移期兜底，新运行时不再写 task_activities.session_key）。多条命中时取新建时间
// 最晚的那条（最可能是这一轮真正的归属）。找不到返回空串，不报错。
//
// G-ZL 设备单库：第一条带 root_id 条件（main_session_key 理论上可被另一 root
// 的同名 key 撞）。其余几条的 session_key 在库内事实唯一（时间戳+随机后缀、
// 不跨设备复用），且命中的 task_id 必属其会话所在 root 的任务，裸查不串 root；
// 若未来 session key 命名改成可碰撞的形式，这几条要一起补 root 条件。
func (s *TaskStore) TaskIDForSession(ctx context.Context, sessionKey string) (string, error) {
	return s.taskIDForSession(ctx, sessionKey, false)
}

// TaskIDForSessionOrRouter 与 TaskIDForSession 同一套绑定，但**多认 Router 的任务
// 范围会话**，排在最后（执行侧优先）。
//
// 只给「这条会话属于哪个任务，不论当前是谁在用它」的调用方：
//   - 收尾续跑（service_finish_outcome.go）：主会话被删、执行侧绑定清空之后任务只剩
//     Router 会话这一条链接，回合结算靠反查任务去补做被 finish_teardown_failed 挡住的收尾。
//   - 会话删除清理（DetachFromSession）：同上，漏认就等于把绑定留成指向已删会话的
//     幽灵引用（#59），Router 下次会照着它复用不存在的会话。
//
// 其余调用方要的是「这个会话在替任务执行」，Router 会话是调度者，不能算进去（理由见
// TaskRuntimeSessionKeys 的注释），所以 widen 只开在这两处。
func (s *TaskStore) TaskIDForSessionOrRouter(ctx context.Context, sessionKey string) (string, error) {
	return s.taskIDForSession(ctx, sessionKey, true)
}

func (s *TaskStore) taskIDForSession(ctx context.Context, sessionKey string, includeRouter bool) (string, error) {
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
		{`SELECT task_id FROM runflows WHERE session_key = ? ORDER BY created_at DESC LIMIT 1`,
			[]any{sessionKey}},
		{`SELECT r.task_id FROM runflow_nodes n JOIN runflows r ON r.id = n.run_id
		 WHERE n.session_key = ? ORDER BY n.created_at DESC LIMIT 1`,
			[]any{sessionKey}},
		// 新运行时的会话绑定：会话里发过 ask_user（统一待办）就归属该任务。
		// Router 提问待办的虚拟会话键（router-question:*）不会命中真实会话键。
		{`SELECT task_id FROM pending_asks WHERE session_key = ? AND task_id != '' ORDER BY created_at DESC LIMIT 1`,
			[]any{sessionKey}},
		// 迁移期兜底：只命中 G-WTQ 之前落库的提问卡/活动行，新运行时不再写。
		{`SELECT task_id FROM task_activities WHERE session_key = ? ORDER BY created_at DESC LIMIT 1`,
			[]any{sessionKey}},
	}
	if includeRouter {
		// Router 会话排在最后：执行侧还有绑定就以执行侧为准。
		lookups = append(lookups, lookup{
			query: `SELECT owner_id FROM router_sessions WHERE scope = ? AND session_key = ? ORDER BY updated_at DESC LIMIT 1`,
			args:  []any{string(RouterScopeTask), sessionKey},
		})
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
