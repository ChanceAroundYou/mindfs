package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	// ErrWorkflowHumanGateNotWaiting：节点当前不是 waiting_user，不能当审批处理。
	ErrWorkflowHumanGateNotWaiting = errors.New("workflow human gate is not waiting for a decision")
	// ErrWorkflowHumanGateAlreadyDecided：同一个人工 gate 只允许一个决定。
	ErrWorkflowHumanGateAlreadyDecided = errors.New("workflow human gate already decided")
)

// DecideWorkflowHumanGate commits the explicit approve/reject decision (D4).
//
// Only a waiting_user row can transition, once. A duplicate of the same decision
// is idempotent (returns the row with changed=false); the opposite decision (or
// a decision racing another one) returns ErrWorkflowHumanGateAlreadyDecided.
// Normal comments never call this path.
func (s *TaskStore) DecideWorkflowHumanGate(ctx context.Context, run *Runflow, runflowNode RunflowNode, decision, commentID, actor string) (RunflowNode, bool, error) {
	if run == nil {
		return RunflowNode{}, false, errors.New("workflow run required")
	}
	var status, eventType string
	switch strings.TrimSpace(decision) {
	case "approve":
		status, eventType = RunflowNodeSuccess, WorkflowEventHumanApproved
	case "reject":
		status, eventType = RunflowNodeCancelled, WorkflowEventHumanRejected
	default:
		return RunflowNode{}, false, fmt.Errorf("invalid human gate decision %q (want approve|reject)", decision)
	}
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	output := map[string]any{"decision": strings.TrimSpace(decision)}
	if c := strings.TrimSpace(commentID); c != "" {
		output["comment_id"] = c
	}
	// decided_by 记录是谁批的：浏览器留空，外部 CLI 落 cli:<user>。
	// 它是审计事实，不参与状态判断。
	if actor = strings.TrimSpace(actor); actor != "" {
		output["decided_by"] = actor
	}
	outputJSON, err := marshalWorkflowJSON(output)
	if err != nil {
		return RunflowNode{}, false, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RunflowNode{}, false, err
	}
	defer tx.Rollback()

	var current, currentReason string
	if err := tx.QueryRowContext(ctx, `SELECT status, pending_reason FROM runflow_nodes WHERE id=?`, runflowNode.ID).Scan(&current, &currentReason); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return RunflowNode{}, false, ErrRunflowNodeNotFound
		}
		return RunflowNode{}, false, err
	}
	if current == status {
		existing, err := scanRunflowNode(tx.QueryRowContext(ctx,
			`SELECT `+runflowNodeColumns+` FROM runflow_nodes WHERE run_id=? AND node_id=? AND loop_path=? AND iteration=?`,
			run.ID, runflowNode.NodeID, runflowNode.LoopPath, runflowNode.Iteration))
		if err != nil {
			return RunflowNode{}, false, err
		}
		return *existing, false, nil
	}
	if current != RunflowNodePending || currentReason != RunflowNodePendingReasonAwaitingApproval {
		return RunflowNode{}, false, ErrWorkflowHumanGateAlreadyDecided
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE runflow_nodes SET status=?, pending_reason='', output_json=?, finished_at=?, updated_at=? WHERE id=? AND status=? AND pending_reason=?`,
		status, outputJSON, stamp, stamp, runflowNode.ID, RunflowNodePending, RunflowNodePendingReasonAwaitingApproval)
	if err != nil {
		return RunflowNode{}, false, err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return RunflowNode{}, false, err
	}
	if changed != 1 {
		return RunflowNode{}, false, ErrWorkflowHumanGateAlreadyDecided
	}

	states := cloneWorkflowStringMap(run.NodeStates)
	states[runflowNode.NodeID] = status
	outputs := cloneWorkflowOutputMap(run.NodeOutputs)
	outputs[runflowNode.NodeID] = output
	statesJSON, err := marshalWorkflowJSON(states)
	if err != nil {
		return RunflowNode{}, false, err
	}
	outputsJSON, err := marshalWorkflowJSON(outputs)
	if err != nil {
		return RunflowNode{}, false, err
	}
	routesJSON, err := marshalWorkflowJSON(run.SelectedRoutes)
	if err != nil {
		return RunflowNode{}, false, err
	}
	updated, err := tx.ExecContext(ctx,
		`UPDATE runflows SET revision=revision+1,node_states_json=?,node_outputs_json=?,selected_routes_json=?,updated_at=? WHERE id=? AND revision=?`,
		statesJSON, outputsJSON, routesJSON, stamp, run.ID, run.Revision)
	if err != nil {
		return RunflowNode{}, false, err
	}
	rows, err := updated.RowsAffected()
	if err != nil {
		return RunflowNode{}, false, err
	}
	if rows != 1 {
		return RunflowNode{}, false, ErrRunConflict
	}
	if _, err := appendRunflowEventTx(ctx, tx, RunflowEvent{
		RunID: run.ID, Type: eventType, NodeID: runflowNode.NodeID, RunflowNodeID: runflowNode.ID,
		Payload: output, CreatedAt: now,
	}); err != nil {
		return RunflowNode{}, false, err
	}
	if err := insertRouterGateDecisionStepTx(ctx, tx, run, runflowNode, strings.TrimSpace(decision), outputJSON, stamp, now); err != nil {
		return RunflowNode{}, false, err
	}
	// 决定的真值是节点终态 + human_approved/human_rejected 事件（含 decided_by /
	// comment_id）+ Router gate 决策 Step。活动流已退役，这里既不再写决定行，
	// 也不再回填历史 gate 卡 —— 老库的存量卡保持原样只读。
	if err := tx.Commit(); err != nil {
		return RunflowNode{}, false, err
	}

	runflowNode.Status = status
	runflowNode.Output = output
	runflowNode.FinishedAt = now
	run.NodeStates = states
	run.NodeOutputs = outputs
	run.Revision++
	run.UpdatedAt = now
	return runflowNode, true, nil
}

// AutoApproveTerminalHumanGate closes a legacy terminal gate that is parked in
// pending（awaiting_approval）. A gate with no outgoing edge has nothing downstream to approve,
// so it must not block the run (2026-11-19 用户裁定).
//
// It deliberately records no user decision: nobody approved anything, and a
// "已批准人工确认节点" record would be a false one. The node's own terminal
// state plus the node_succeeded event carry the fact.
func (s *TaskStore) AutoApproveTerminalHumanGate(ctx context.Context, run *Runflow, runflowNode RunflowNode) (RunflowNode, bool, error) {
	if run == nil {
		return RunflowNode{}, false, errors.New("workflow run required")
	}
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	output := map[string]any{"auto_approved": true, "status": RunflowNodeSuccess}
	for k, v := range runflowNode.Output {
		output[k] = v
	}
	outputJSON, err := marshalWorkflowJSON(output)
	if err != nil {
		return RunflowNode{}, false, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RunflowNode{}, false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`UPDATE runflow_nodes SET status=?, pending_reason='', output_json=?, finished_at=?, updated_at=? WHERE id=? AND status=? AND pending_reason=?`,
		RunflowNodeSuccess, outputJSON, stamp, stamp, runflowNode.ID, RunflowNodePending, RunflowNodePendingReasonAwaitingApproval)
	if err != nil {
		return RunflowNode{}, false, err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return RunflowNode{}, false, err
	}
	if changed != 1 {
		// 行不在预期 parked 形态（pending+awaiting_approval）：本事务已无
		// 可提交内容，必须先释放连接再重查——否则单连接池里事务占着唯一
		// 连接、下面的查询等自己，永久死锁。
		_ = tx.Rollback()
		existing, err := s.RunflowNodeByKey(ctx, run.ID, runflowNode.NodeID, runflowNode.LoopPath, runflowNode.Iteration)
		if err != nil {
			return RunflowNode{}, false, err
		}
		return existing, false, nil
	}

	states := cloneWorkflowStringMap(run.NodeStates)
	states[runflowNode.NodeID] = RunflowNodeSuccess
	outputs := cloneWorkflowOutputMap(run.NodeOutputs)
	outputs[runflowNode.NodeID] = output
	statesJSON, err := marshalWorkflowJSON(states)
	if err != nil {
		return RunflowNode{}, false, err
	}
	outputsJSON, err := marshalWorkflowJSON(outputs)
	if err != nil {
		return RunflowNode{}, false, err
	}
	routesJSON, err := marshalWorkflowJSON(run.SelectedRoutes)
	if err != nil {
		return RunflowNode{}, false, err
	}
	updated, err := tx.ExecContext(ctx,
		`UPDATE runflows SET revision=revision+1,node_states_json=?,node_outputs_json=?,selected_routes_json=?,updated_at=? WHERE id=? AND revision=?`,
		statesJSON, outputsJSON, routesJSON, stamp, run.ID, run.Revision)
	if err != nil {
		return RunflowNode{}, false, err
	}
	rows, err := updated.RowsAffected()
	if err != nil {
		return RunflowNode{}, false, err
	}
	if rows != 1 {
		return RunflowNode{}, false, ErrRunConflict
	}
	if _, err := appendRunflowEventTx(ctx, tx, RunflowEvent{
		RunID: run.ID, Type: WorkflowEventNodeSucceeded, NodeID: runflowNode.NodeID, RunflowNodeID: runflowNode.ID,
		Payload:   map[string]any{"auto_approved": true, "status": RunflowNodeSuccess},
		CreatedAt: now,
	}); err != nil {
		return RunflowNode{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return RunflowNode{}, false, err
	}

	runflowNode.Status = RunflowNodeSuccess
	runflowNode.Output = output
	runflowNode.FinishedAt = now
	run.NodeStates = states
	run.NodeOutputs = outputs
	run.Revision++
	run.UpdatedAt = now
	return runflowNode, true, nil
}
