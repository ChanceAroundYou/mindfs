package kanban

import (
	"context"
	"fmt"
	"time"
)

// RebindWorkflowNodeSession 把已收尾但未成功的节点行重绑到另一个会话
// （G-ZM P1.3，#78 恢复）。与 BindWorkflowNodeSession 的区别：那条只服务
// running 行的启动落盘；这条只认非成功且未被等待占用的行 —— fail/cancelled，
// 以及 pending 但不在等答复/审批（含 recovery_required，收敛后承接旧
// unknown 的那类行）。唯一节点模型下一个节点一行，CAS 条件
// （id + gen + binding_version + 状态口径）即全部护栏。只改 session_key
// 一行事实，不动节点投影、不自动续跑。
func (s *TaskStore) RebindWorkflowNodeSession(ctx context.Context, runflowNode RunflowNode, sessionKey string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx, `UPDATE runflow_nodes SET session_key=?, binding_version=binding_version+1, updated_at=?
WHERE id=? AND (status IN (?,?) OR (status=? AND pending_reason NOT IN (?,?,?))) AND run_id=? AND node_id=? AND session_key=? AND binding_version=? AND execution_gen=?`,
		sessionKey, now, runflowNode.ID, RunflowNodeFail, RunflowNodeCancelled,
		RunflowNodePending, RunflowNodePendingReasonAwaitingApproval, RunflowNodePendingReasonAwaitingAnswer, RunflowNodePendingReasonAwaitingUser,
		runflowNode.RunID, runflowNode.NodeID, runflowNode.SessionKey, runflowNode.BindingVersion, runflowNode.ExecutionGen)
	if err != nil {
		return err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return fmt.Errorf("workflow node run %s cannot rebind session: stale row state", runflowNode.ID)
	}
	if _, err := appendRunflowEventTx(ctx, tx, RunflowEvent{
		RunID: runflowNode.RunID, Type: WorkflowEventNodeSessionBound, NodeID: runflowNode.NodeID, RunflowNodeID: runflowNode.ID,
		Payload: map[string]any{"session_key": sessionKey, "previous_session_key": runflowNode.SessionKey, "rebind": true},
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// WorkflowNodesWithHistory reads current bindings and prior sessions in one
// snapshot. Only the detail view needs history, never the scheduling loop.
func (s *TaskStore) WorkflowNodesWithHistory(ctx context.Context, runID string) ([]RunflowNode, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	nodes, err := listRunflowNodes(ctx, tx, runID)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*RunflowNode, len(nodes))
	for i := range nodes {
		byID[nodes[i].ID] = &nodes[i]
	}
	rows, err := tx.QueryContext(ctx, `SELECT node_run_id,json_extract(payload_json,'$.previous_session_key') AS previous
 FROM runflow_events WHERE run_id=? AND type IN (?,?) AND previous<>''
 GROUP BY node_run_id,previous ORDER BY MAX(seq) DESC`, runID, WorkflowEventNodeSessionBound, WorkflowEventNodeQueued)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, key string
		if err := rows.Scan(&id, &key); err != nil {
			return nil, err
		}
		if node := byID[id]; node != nil && key != node.SessionKey {
			node.SessionHistory = append(node.SessionHistory, key)
		}
	}
	return nodes, rows.Err()
}
