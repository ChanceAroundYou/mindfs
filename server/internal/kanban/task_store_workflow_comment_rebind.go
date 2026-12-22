package kanban

import (
	"context"
	"strings"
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
	// 事务已经开着，这几步必须走 tx：裸库拿不到第二个连接，会把自己锁死。
	// q.node_id 存图节点 id（投递目标按它匹配），入参 nodeID 就是它。
	// 两道闸：留言必须绑在这个运行的这个图节点上；目标尝试要么还没绑会话（重试
	// 刚建、会话随后才绑，世代自然翻新），要么这次要给的会话就是它现在那只、
	// 且世代还是留言记下的那一代 —— 会话被重绑过就把留言留在 needs_user。
	bindingVersion := runflowNodeBindingVersionTx(ctx, tx, runflowNodeID)
	rows, err := tx.QueryContext(ctx, `
SELECT q.id FROM message_queue q
WHERE q.task_id = ? AND q.target_kind = ? AND q.state = ?
  AND EXISTS (SELECT 1 FROM runflow_nodes b
              WHERE b.id = q.node_run_id AND b.run_id = ? AND b.node_id = q.node_id)
  AND EXISTS (SELECT 1 FROM runflow_nodes t
              WHERE t.id = ? AND t.run_id = ? AND t.node_id = ?
                AND (t.session_key = '' OR (t.session_key = ? AND t.binding_version = q.binding_version)))`,
		taskID, MessageTargetNode, string(MessageStateNeedsUser), runID,
		runflowNodeID, runID, nodeID, sessionKey)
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
	queue := s.MessageQueueTx(tx)
	for _, id := range ids {
		if _, err := queue.RetargetMessage(ctx, id, runID, nodeID, runflowNodeID, sessionKey, bindingVersion, MessageStateQueued); err != nil {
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
SELECT COUNT(*) FROM runflow_nodes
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
SELECT q.id FROM message_queue q
WHERE q.task_id = ? AND q.target_kind = ? AND q.state = ? AND q.node_id = ''`,
		taskID, MessageTargetNode, string(MessageStatePendingPhase))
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
	// 事务已经开着，这几步必须走 tx：裸库拿不到第二个连接，会把自己锁死。
	bindingVersion := runflowNodeBindingVersionTx(ctx, tx, runflowNodeID)
	graphNodeID := runflowGraphNodeIDTx(ctx, tx, runflowNodeID)
	queue := s.MessageQueueTx(tx)
	for _, id := range ids {
		if _, err := queue.RetargetMessage(ctx, id, runID, graphNodeID, runflowNodeID, sessionKey, bindingVersion, MessageStateQueued); err != nil {
			return 0, err
		}
	}
	return int64(len(ids)), tx.Commit()
}
