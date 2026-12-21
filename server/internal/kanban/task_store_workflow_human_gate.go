package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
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
	var status, eventType, activityType, body, severity, class string
	switch strings.TrimSpace(decision) {
	case "approve":
		status, eventType = RunflowNodeSuccess, WorkflowEventHumanApproved
		activityType, body = ActivityTypeSystemEvent, "已批准人工确认节点"
	case "reject":
		status, eventType = RunflowNodeCancelled, WorkflowEventHumanRejected
		// 拒绝是用户自己刚做的决定，不是系统告警：留默认浅灰，折进诊断。
		activityType, body, severity, class = ActivityTypeAttention, "已拒绝人工确认节点", ActivitySeverityInfo, ActivityClassDiagnostic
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
		body = body + "（" + actor + "）"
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
	activityBody := body
	if c := strings.TrimSpace(commentID); c != "" {
		activityBody += "（决定留言 " + c + "）"
	}
	gateID := "wf:" + runflowNode.ID + ":human_waiting"
	var gatePayload string
	if err := tx.QueryRowContext(ctx,
		`SELECT payload_json FROM task_activities WHERE task_id=? AND id=?`, run.TaskID, gateID).Scan(&gatePayload); err == nil {
		merged := map[string]any{}
		if strings.TrimSpace(gatePayload) != "" {
			_ = json.Unmarshal([]byte(gatePayload), &merged)
		}
		merged["decision"] = strings.TrimSpace(decision)
		merged["status"] = status
		encoded, err := marshalWorkflowJSON(merged)
		if err != nil {
			return RunflowNode{}, false, err
		}
		gateStatus := ActivityStatusCompleted
		if status == RunflowNodeCancelled {
			gateStatus = ActivityStatusCancelled
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE task_activities SET status=?, payload_json=?, updated_at=?, completed_at=? WHERE task_id=? AND id=?`,
			gateStatus, encoded, stamp, stamp, run.TaskID, gateID); err != nil {
			return RunflowNode{}, false, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return RunflowNode{}, false, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO task_activities (id, task_id, root_id, type, author, role, body, workflow_choice, workflow_version_id, severity, class, run_id, node_run_id, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(task_id,id) DO NOTHING`,
		"wf:"+runflowNode.ID+":human:"+strings.TrimSpace(decision), run.TaskID, s.root.ID, activityType, "user", RoleUser,
		activityBody, CommentWorkflowChoiceEmpty, "", severity, class, run.ID, runflowNode.ID, stamp); err != nil {
		return RunflowNode{}, false, err
	}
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
// It deliberately writes no extra user-role activity (unlike an explicit
// approve): nobody approved anything, and a "已批准人工确认节点" bubble would be
// a false record. The gate activity itself is settled with auto_approved.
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
	gateID := "wf:" + runflowNode.ID + ":human_waiting"
	var gatePayload string
	if err := tx.QueryRowContext(ctx,
		`SELECT payload_json FROM task_activities WHERE task_id=? AND id=?`, run.TaskID, gateID).Scan(&gatePayload); err == nil {
		merged := map[string]any{}
		if strings.TrimSpace(gatePayload) != "" {
			_ = json.Unmarshal([]byte(gatePayload), &merged)
		}
		merged["auto_approved"] = true
		merged["status"] = RunflowNodeSuccess
		encoded, err := marshalWorkflowJSON(merged)
		if err != nil {
			return RunflowNode{}, false, err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE task_activities SET status=?, payload_json=?, updated_at=?, completed_at=? WHERE task_id=? AND id=?`,
			ActivityStatusCompleted, encoded, stamp, stamp, run.TaskID, gateID); err != nil {
			return RunflowNode{}, false, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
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
