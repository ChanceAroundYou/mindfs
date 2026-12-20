package kanban

import "context"

// CountOpenRunflowNodesOnSession 统计同一 Run 里绑着同一 Session 的其它非终态
// RunflowNode（排除 excludeID）。>0 表示那个会话进程同时在服务兄弟节点：terminate
// 收会话会杀整棵进程树，不能为取消一个节点而收掉共享会话（I-1）。
// waiting_user / unknown 也算非终态：进程可能还活着，同样不能收。
func (s *TaskStore) CountOpenRunflowNodesOnSession(ctx context.Context, runID, sessionKey, excludeID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM workflow_node_runs
WHERE run_id=? AND session_key=? AND id<>?
  AND status NOT IN (?, ?, ?, ?)`,
		runID, sessionKey, excludeID,
		RunflowNodeSuccess, RunflowNodeFail, RunflowNodeCancelled, RunflowNodeSkipped).Scan(&n)
	return n, err
}
