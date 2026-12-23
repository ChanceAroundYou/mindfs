package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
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
	return s.rebindWorkflowNodeSession(ctx, runflowNode, sessionKey, "", false, false)
}

// RebindWorkflowNodeSessionForRouter is the explicit user/Router switch path.
// It also accepts a running row after the caller has interrupted that turn;
// late results from the old session are rejected by the session_key CAS.
func (s *TaskStore) RebindWorkflowNodeSessionForRouter(ctx context.Context, runflowNode RunflowNode, sessionKey, reason string, allowRunning bool) error {
	return s.rebindWorkflowNodeSession(ctx, runflowNode, sessionKey, reason, allowRunning, true)
}

func (s *TaskStore) rebindWorkflowNodeSession(ctx context.Context, runflowNode RunflowNode, sessionKey, reason string, allowRunning bool, clearQueued bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	statusClause := `(status IN (?,?) OR (status=? AND pending_reason NOT IN (?,?,?)))`
	args := []any{sessionKey, now, runflowNode.ID, RunflowNodeFail, RunflowNodeCancelled,
		RunflowNodePending, RunflowNodePendingReasonAwaitingApproval, RunflowNodePendingReasonAwaitingAnswer, RunflowNodePendingReasonAwaitingUser}
	if allowRunning {
		statusClause = `(status IN (?,?) OR status=? OR (status=? AND pending_reason NOT IN (?,?,?)))`
		args = []any{sessionKey, now, runflowNode.ID, RunflowNodeFail, RunflowNodeCancelled, RunflowNodeRunning,
			RunflowNodePending, RunflowNodePendingReasonAwaitingApproval, RunflowNodePendingReasonAwaitingAnswer, RunflowNodePendingReasonAwaitingUser}
	}
	if allowRunning && runflowNode.Status == RunflowNodeSuccess {
		statusClause = "status=?"
		args = append(args[:3], RunflowNodeSuccess)
	}
	setInput := ""
	queryArgs := args
	if runflowNode.Input != nil {
		cleaned := make(map[string]any, len(runflowNode.Input))
		for k, v := range runflowNode.Input {
			if k != workflowNodeSessionModeKey {
				cleaned[k] = v
			}
		}
		raw, err := json.Marshal(cleaned)
		if err != nil {
			return err
		}
		setInput = ", input_json=?"
		queryArgs = append([]any{sessionKey, now, string(raw), runflowNode.ID}, args[3:]...)
	}
	res, err := tx.ExecContext(ctx, `UPDATE runflow_nodes SET session_key=?, binding_version=binding_version+1, updated_at=?`+setInput+`
WHERE id=? AND `+statusClause+` AND run_id=? AND node_id=? AND session_key=? AND binding_version=? AND execution_gen=?`,
		append(queryArgs, runflowNode.RunID, runflowNode.NodeID, runflowNode.SessionKey, runflowNode.BindingVersion, runflowNode.ExecutionGen)...)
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
	if clearQueued {
		if err := s.clearNodeQueueAfterSessionRebindTx(ctx, tx, runflowNode, strings.TrimSpace(sessionKey)); err != nil {
			return err
		}
	}
	payload := map[string]any{"session_key": sessionKey, "previous_session_key": runflowNode.SessionKey, "rebind": true}
	if sessionKey == "" {
		payload["unbind"] = true
	}
	if strings.TrimSpace(reason) != "" {
		payload["reason"] = strings.TrimSpace(reason)
	}
	if _, err := appendRunflowEventTx(ctx, tx, RunflowEvent{
		RunID: runflowNode.RunID, Type: WorkflowEventNodeSessionBound, NodeID: runflowNode.NodeID, RunflowNodeID: runflowNode.ID,
		Payload: payload,
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// clearNodeQueueAfterSessionRebindTx applies §7.3 rule 7 inside the rebind
// transaction: explicit unbind drops the whole node queue; explicit switch
// drops rows that no longer match the new binding.
func (s *TaskStore) clearNodeQueueAfterSessionRebindTx(ctx context.Context, tx *sql.Tx, node RunflowNode, sessionKey string) error {
	var taskID string
	if err := tx.QueryRowContext(ctx, `SELECT task_id FROM runflows WHERE id=?`, node.RunID).Scan(&taskID); err != nil {
		return err
	}
	queue := s.MessageQueueTx(tx)
	target := MessageTarget{
		TaskID: taskID, Kind: MessageTargetNode, RunflowID: node.RunID, NodeID: node.NodeID,
		SessionKey: sessionKey, BindingVersion: node.BindingVersion + 1,
	}
	if sessionKey == "" {
		_, err := queue.ClearTarget(ctx, target)
		return err
	}
	_, err := queue.ClearStale(ctx, target)
	return err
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
	rows, err := tx.QueryContext(ctx, `SELECT node_run_id,json_extract(payload_json,'$.previous_session_key') AS previous,
 COALESCE(json_extract(payload_json,'$.reason'),''), created_at
 FROM runflow_events WHERE run_id=? AND type IN (?,?) AND previous<>''
 ORDER BY seq DESC`, runID, WorkflowEventNodeSessionBound, WorkflowEventNodeQueued)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var id, key, reason, switchedAt string
		if err := rows.Scan(&id, &key, &reason, &switchedAt); err != nil {
			return nil, err
		}
		node := byID[id]
		if node == nil || key == node.SessionKey || seen[id+"\x00"+key] {
			continue
		}
		seen[id+"\x00"+key] = true
		node.SessionHistory = append(node.SessionHistory, key)
		node.SessionSwitchHistory = append(node.SessionSwitchHistory, WorkflowNodeSessionHistoryEntry{
			SessionKey: key, SwitchedAt: switchedAt, Reason: reason,
		})
	}
	return nodes, rows.Err()
}

// TaskBindingSessionKeys includes prior bindings even after their node was
// unbound. Preview and bind must use the same task boundary.
func (s *TaskStore) TaskBindingSessionKeys(ctx context.Context, taskID string) ([]string, error) {
	keys, err := s.TaskRelatedSessionKeys(ctx, taskID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT json_extract(e.payload_json,'$.previous_session_key') AS previous
 FROM runflow_events e JOIN runflows r ON r.id=e.run_id
 WHERE r.task_id=? AND e.type IN (?,?) AND previous<>''`, taskID, WorkflowEventNodeSessionBound, WorkflowEventNodeQueued)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		seen[k] = true
	}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		if !seen[k] {
			keys = append(keys, k)
			seen[k] = true
		}
	}
	return keys, rows.Err()
}
