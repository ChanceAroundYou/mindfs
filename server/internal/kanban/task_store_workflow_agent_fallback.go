package kanban

import (
	"context"
	"database/sql"
	"errors"
)

// LatestTaskAgentSelection 返回该任务最近一次真正执行过的 Agent 档。内置单节点
// 回合缺 agent 时用它兜底：Router 发起的 message_agent 从不带 payload，没有这层
// 兜底就会造出一张没有 agent 的图，节点执行时以 "agent required" 立刻失败。
func (s *TaskStore) LatestTaskAgentSelection(ctx context.Context, taskID string) (agent, model string, err error) {
	if s == nil || s.db == nil {
		return "", "", errors.New("task store unavailable")
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT nr.agent, nr.model FROM workflow_node_runs nr
		 JOIN workflow_runs w ON w.id = nr.run_id
		 WHERE w.task_id = ? AND TRIM(nr.agent) <> ''
		 ORDER BY nr.created_at DESC LIMIT 1`, taskID)
	if err := row.Scan(&agent, &model); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", nil
		}
		return "", "", err
	}
	return agent, model, nil
}
