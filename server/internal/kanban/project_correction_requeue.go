package kanban

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// guardProjectCorrectionRequeueTx admits a project resume while the node CAS
// holds the writer lock. A full project keeps the instruction queued.
func guardProjectCorrectionRequeueTx(ctx context.Context, tx *sql.Tx, run *Runflow, now time.Time) error {
	if err := checkCurrentWorkflowTx(ctx, tx, run.TaskID, run.ID); err != nil {
		return err
	}
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id=?`, run.TaskID).Scan(&status); err != nil {
		return err
	}
	if status != StatusPending && status != StatusRunning {
		return ErrRunflowNodeNotActionable
	}
	if status == StatusRunning {
		return nil
	}
	return admitRequeuedNodeTx(ctx, tx, run.TaskID, now)
}

func appendProjectRetriedTx(ctx context.Context, tx *sql.Tx, old, next RunflowNode, reason string, now time.Time) error {
	_, err := appendRunflowEventTx(ctx, tx, RunflowEvent{RunID: old.RunID, Type: WorkflowEventNodeRetried, NodeID: old.NodeID, RunflowNodeID: old.ID, Payload: map[string]any{"execution_gen": next.ExecutionGen, "reason": reason, "session_mode": next.Input[workflowNodeSessionModeKey]}, CreatedAt: now})
	return err
}

// Ordinary retries retain their existing admission and event behavior.
func finishOrdinaryRetry(ctx context.Context, store *TaskStore, run *Runflow, task Task, original, retried RunflowNode, reason, mode string) (bool, error) {
	if _, err := store.AppendRunflowEvent(ctx, RunflowEvent{RunID: run.ID, Type: WorkflowEventNodeRetried, NodeID: original.NodeID, RunflowNodeID: retried.ID, Payload: map[string]any{"execution_gen": retried.ExecutionGen, "reason": strings.TrimSpace(reason), "session_mode": mode}}); err != nil {
		return false, err
	}
	if err := store.UpdateTaskStatus(ctx, task.ID, StatusRunning, false); err != nil {
		if errors.Is(err, ErrProjectExecLimitReached) {
			return true, nil
		}
		return false, err
	}
	return false, nil
}

func noteWorkflowRetry(ctx context.Context, store *TaskStore, taskID, graphNode string, retried RunflowNode, reason, mode string) {
	_ = store.AddEvent(ctx, TaskEvent{
		ID: newID("event"), TaskID: taskID, Type: "workflow_node_retried",
		Payload:   eventPayload(map[string]any{"graph_node_id": graphNode, "node_id": retried.ID, "execution_gen": retried.ExecutionGen, "reason": strings.TrimSpace(reason), "session_mode": mode}),
		CreatedAt: time.Now().UTC(),
	})
}
