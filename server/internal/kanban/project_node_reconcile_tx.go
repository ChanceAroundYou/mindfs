package kanban

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"
)

// Project reconciliation must validate and apply the approved snapshot under
// the same writer lock as the effect receipt, even when already aligned.
func (s *TaskStore) reconcileProjectNodeTx(ctx context.Context, taskID, nodeID, reason string, expected *RunflowNode, expectedRun *Runflow) (NodeStateReconcile, error) {
	if expectedRun == nil || expectedRun.TaskID != taskID || expected.RunID != expectedRun.ID || expected.NodeID != nodeID {
		return NodeStateReconcile{}, ErrProjectActionSubmitConflict
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return NodeStateReconcile{}, err
	}
	defer tx.Rollback()
	// Acquire the writer lock before reading the target so no binding or node
	// mutation can slip between validation and an already-aligned receipt.
	res, err := tx.ExecContext(ctx, `UPDATE runflows SET revision=revision WHERE id=? AND task_id=? AND revision=?`, expectedRun.ID, taskID, expectedRun.Revision)
	if err != nil {
		return NodeStateReconcile{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return NodeStateReconcile{}, err
	}
	if n != 1 {
		return NodeStateReconcile{}, ErrProjectActionSubmitConflict
	}
	if err := checkCurrentWorkflowTx(ctx, tx, taskID, expectedRun.ID); err != nil {
		return NodeStateReconcile{}, fmt.Errorf("%w: %w", ErrProjectActionSubmitConflict, err)
	}
	run, err := scanRunflow(tx.QueryRowContext(ctx, `SELECT `+runflowColumns+` FROM runflows WHERE id=?`, expectedRun.ID))
	if err != nil {
		return NodeStateReconcile{}, err
	}
	if run.Revision != expectedRun.Revision || run.TaskID != taskID {
		return NodeStateReconcile{}, ErrProjectActionSubmitConflict
	}
	node, ok := run.Graph.node(nodeID)
	if !ok || node.Kind != NodeKindAgent {
		return NodeStateReconcile{}, ErrProjectActionSubmitConflict
	}
	rows, err := listRunflowNodes(ctx, tx, run.ID)
	if err != nil {
		return NodeStateReconcile{}, err
	}
	row, ok := workflowLatestTopLevelRunflowNodes(rows)[nodeID]
	if !ok || !sameExecutionBinding(*expected, row) || row.Status != expected.Status || row.PendingReason != expected.PendingReason || row.LoopPath != expected.LoopPath || row.Iteration != expected.Iteration || row.WorktreeID != expected.WorktreeID || !reflect.DeepEqual(row.Output, expected.Output) {
		return NodeStateReconcile{}, ErrProjectActionSubmitConflict
	}
	if unverified, _ := row.Output["unverified"].(bool); unverified {
		return NodeStateReconcile{}, ErrProjectActionSubmitConflict
	}
	out := NodeStateReconcile{RunID: run.ID}
	from, to := strings.TrimSpace(run.NodeStates[nodeID]), strings.TrimSpace(row.Status)
	if to == "" {
		out.Skipped = append(out.Skipped, NodeStateCorrection{NodeID: nodeID, From: from, Reason: "no node run row: there is no execution fact to align to"})
		return out, nil
	}
	if from == RunflowNodeCancelled {
		out.Skipped = append(out.Skipped, NodeStateCorrection{NodeID: nodeID, From: from, To: to, Reason: "the run projection was frozen by supersede; aligning it back would resurrect a replaced run"})
		return out, nil
	}
	if from != to {
		out.Changed = append(out.Changed, NodeStateCorrection{NodeID: nodeID, From: from, To: to, Reason: "aligned to the latest node run attempt"})
		if run.NodeStates == nil {
			run.NodeStates = map[string]string{}
		}
		run.NodeStates[nodeID] = to
		if err := s.saveRunflowTx(ctx, tx, run); err != nil {
			return NodeStateReconcile{}, err
		}
		ev := TaskEvent{ID: newID("event"), TaskID: taskID, Type: "workflow_node_state_reconciled", Payload: eventPayload(map[string]any{"run_id": run.ID, "reason": reason, "changed": reconcileAuditList(out.Changed)}), CreatedAt: time.Now().UTC()}
		if err := insertTaskEvent(ctx, tx, ev); err != nil {
			return NodeStateReconcile{}, fmt.Errorf("reconcile audit: %w", err)
		}
	}
	if err := recordProjectEffect(ctx, tx, taskID, run.ID, "control_node"); err != nil {
		return NodeStateReconcile{}, err
	}
	if err := tx.Commit(); err != nil {
		return NodeStateReconcile{}, err
	}
	return out, nil
}
