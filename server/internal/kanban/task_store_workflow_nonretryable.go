package kanban

import "context"

// nonRetryableTripThreshold 是同一任务上同一不可重试错误的连击阈值。到阈值就熔断，
// 不再开新 Run：这类错误重试也不会成功，继续投只会让「一直报错、一直开新」转下去。
const nonRetryableTripThreshold = 2

// RecentSameFailure 返回该任务最近的内置单节点失败里，连续同一条错误文本；
// 不足阈值或错误各不相同返回空串。中间夹着别的结局就说明故障已经不同，
// 不该继续挡着任务。
func (s *TaskStore) RecentSameFailure(ctx context.Context, taskID string) string {
	if s == nil || s.db == nil {
		return ""
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT nr.output_json FROM workflow_node_runs nr
		 JOIN workflow_runs w ON w.id = nr.run_id
		 WHERE w.task_id = ? AND w.workflow_id = ? AND nr.status = ?
		 ORDER BY nr.created_at DESC LIMIT ?`,
		taskID, WorkflowBuiltInID, RunflowNodeFail, nonRetryableTripThreshold)
	if err != nil {
		return ""
	}
	defer rows.Close()
	seen := ""
	hits := 0
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return ""
		}
		got := runflowNodeErrorMessage(raw)
		if got == "" {
			return ""
		}
		if seen != "" && got != seen {
			return ""
		}
		seen = got
		hits++
	}
	if hits < nonRetryableTripThreshold {
		return ""
	}
	return seen
}

// runflowNodeErrorMessage 取 RunflowNode 输出里的 error 文本。
func runflowNodeErrorMessage(raw string) string {
	out, err := unmarshalWorkflowJSON[map[string]any](raw)
	if err != nil {
		return ""
	}
	got, _ := out["error"].(string)
	return got
}
