package kanban

import (
	"context"
	"database/sql"
	"errors"
)

// G-WTQ 退役：新运行时的存活真值是 runflow_nodes（session_key/created_at/
// last_output_at），巡检不再读 AgentReply 活动行。旧运行时的在飞回复行也不在这里
// 读：重启后由启动恢复收口（settleOrphanDirectReplies / recoverRunflowsOnStartup），
// 在飞 Run 的节点本就在本表里。

// runningTurnNodeReplies 把 running 节点读成「在飞回合」：run_id/session_key/
// 创建时间充当健康证据；排队中的 pending 节点不算在飞（等待审批/回答的回合由
// OpenNodes 与完成判定覆盖，水位未知也不该报停滞）。水位由调用方从进程内
// 水位表叠加。
func runningTurnNodeReplies(ctx context.Context, store *TaskStore, taskID string) ([]taskHealthReply, error) {
	rows, err := store.db.QueryContext(ctx, `
SELECT n.run_id, COALESCE(n.session_key, ''), n.created_at
FROM runflow_nodes n
JOIN runflows r ON r.id = n.run_id
WHERE r.task_id = ? AND n.status = ?
ORDER BY n.created_at ASC, n.rowid ASC`, taskID, RunflowNodeRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []taskHealthReply
	for rows.Next() {
		var reply taskHealthReply
		var created string
		if err := rows.Scan(&reply.RunID, &reply.SessionKey, &created); err != nil {
			return nil, err
		}
		reply.CreatedAt = parseActivityTime(created)
		out = append(out, reply)
	}
	return out, rows.Err()
}

// liveNodeTurnExists 报告任务是否还有可能在产出的节点（pending/running，排除
// recovery_required —— 执行事实待核的等待不算「还在生成」）。这是新运行时
// 「还有回复在生成」的判据；旧回复行由调用方另做兼容回退。
func liveNodeTurnExists(ctx context.Context, store *TaskStore, taskID string) (bool, error) {
	var one int
	err := store.db.QueryRowContext(ctx, `
SELECT 1 FROM runflow_nodes n
JOIN runflows r ON r.id = n.run_id
WHERE r.task_id = ? AND n.status IN (?, ?)
  AND NOT (n.status = ? AND COALESCE(n.pending_reason, '') = ?)
LIMIT 1`,
		taskID, RunflowNodePending, RunflowNodeRunning,
		RunflowNodePending, RunflowNodePendingReasonRecoveryRequired).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}
