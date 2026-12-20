package kanban

import (
	"context"
	"strings"
	"time"
)

// RebindNeedsUserComments 把「绑定节点失败/取消」的留言重新挂到同节点的新尝试上。
//
// 只认同一个 run+node 的历史尝试：留言绝不能跟着重试漂到别的节点。返回改动的
// 留言数；没有匹配行时返回 0，不报错（重试跟留言无关是正常情况）。
func (s *TaskStore) RebindNeedsUserComments(ctx context.Context, taskID, runID, nodeID, runflowNodeID, sessionKey string) (int64, error) {
	taskID = strings.TrimSpace(taskID)
	runID = strings.TrimSpace(runID)
	nodeID = strings.TrimSpace(nodeID)
	runflowNodeID = strings.TrimSpace(runflowNodeID)
	if taskID == "" || runID == "" || nodeID == "" || runflowNodeID == "" {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `
SELECT request_id FROM continue_requests
WHERE task_id = ? AND status = ? AND node_run_id IN (
  SELECT id FROM workflow_node_runs WHERE run_id = ? AND node_id = ?
) AND NOT EXISTS (
  SELECT 1 FROM message_queue q
  WHERE q.task_id=continue_requests.task_id AND q.target_kind=?
    AND q.idempotency_key='node:'||continue_requests.comment_id
    AND (q.runflow_id<>? OR q.node_id<>? OR q.target_session_key<>? OR NOT EXISTS (
      SELECT 1 FROM workflow_node_runs n WHERE n.id=? AND n.run_id=q.runflow_id
        AND n.node_id=q.node_id AND n.session_key=q.target_session_key AND n.binding_version=q.binding_version
    ))
)`, taskID, ContinueRequestNeedsUser, runID, nodeID, MessageTargetNode, runID, nodeID, sessionKey, runflowNodeID)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	now := time.Now().UTC().Format(routerTimeLayout)
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `
UPDATE continue_requests SET status = ?, node_run_id = ?, session_key = ?, updated_at = ?
WHERE task_id = ? AND request_id = ? AND status = ?`,
			ContinueRequestQueued, runflowNodeID, sessionKey, now, taskID, id, ContinueRequestNeedsUser); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE outbox_items SET status = ?, node_run_id = ?, session_key = ?, updated_at = ?
WHERE task_id = ? AND request_id = ?`,
			ContinueRequestQueued, runflowNodeID, sessionKey, now, taskID, id); err != nil {
			return 0, err
		}
	}
	return int64(len(ids)), tx.Commit()
}

// BindPendingPhaseComments 把「空闲阶段发布的留言」挂到刚开始的节点尝试上。
//
// 只在同 run 恰好有一个带会话的活动节点时绑定：多个节点同时跑时不扇出，留言
// 继续 pending_phase，等唯一活动节点收敛后再投。返回绑定的留言数。
func (s *TaskStore) BindPendingPhaseComments(ctx context.Context, taskID, runID, runflowNodeID, sessionKey string) (int64, error) {
	taskID = strings.TrimSpace(taskID)
	runID = strings.TrimSpace(runID)
	runflowNodeID = strings.TrimSpace(runflowNodeID)
	sessionKey = strings.TrimSpace(sessionKey)
	if taskID == "" || runID == "" || runflowNodeID == "" || sessionKey == "" {
		return 0, nil
	}
	var active int
	if err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM workflow_node_runs
WHERE run_id = ? AND status = ? AND session_key <> ''`,
		runID, RunflowNodeRunning).Scan(&active); err != nil {
		return 0, err
	}
	if active != 1 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `
SELECT request_id FROM continue_requests WHERE task_id = ? AND status = ?`,
		taskID, ContinueRequestPendingPhase)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	now := time.Now().UTC().Format(routerTimeLayout)
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `
UPDATE continue_requests SET status = ?, node_run_id = ?, session_key = ?, updated_at = ?
WHERE task_id = ? AND request_id = ? AND status = ?`,
			ContinueRequestQueued, runflowNodeID, sessionKey, now, taskID, id, ContinueRequestPendingPhase); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE outbox_items SET status = ?, node_run_id = ?, session_key = ?, updated_at = ?
WHERE task_id = ? AND request_id = ?`,
			ContinueRequestQueued, runflowNodeID, sessionKey, now, taskID, id); err != nil {
			return 0, err
		}
	}
	return int64(len(ids)), tx.Commit()
}
