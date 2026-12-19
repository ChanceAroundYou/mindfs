package kanban

import (
	"context"
	"time"
)

// Reopen the logical node in place. Advancing the generation fences callbacks
// from the completed execution even if its session is reused.
func (s *TaskStore) reopenSuccessfulNode(ctx context.Context, old, next NodeRun) (NodeRun, bool, error) {
	next.ID, next.Attempt, next.PrevAttemptID = old.ID, old.Attempt, old.PrevAttemptID
	next.ExecutionGen = old.ExecutionGen + 1
	next.WorktreeID, next.WorktreePath, next.WorktreeBranch = old.WorktreeID, old.WorktreePath, old.WorktreeBranch
	input, err := marshalWorkflowJSON(next.Input)
	if err != nil {
		return NodeRun{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return NodeRun{}, false, err
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	res, err := tx.ExecContext(ctx, `UPDATE workflow_node_runs SET status=?,session_key=?,binding_version=?,execution_gen=?,model=?,input_json=?,output_json='{}',started_at='',finished_at='',not_before='',updated_at=?
 WHERE id=? AND run_id=? AND node_id=? AND status=? AND session_key=? AND binding_version=? AND execution_gen=? AND attempt=(SELECT MAX(attempt) FROM workflow_node_runs WHERE run_id=? AND node_id=?)`, NodeRunQueued, next.SessionKey, next.BindingVersion, next.ExecutionGen, next.Model, input, now.Format(time.RFC3339Nano), old.ID, old.RunID, old.NodeID, NodeRunSuccess, old.SessionKey, old.BindingVersion, old.ExecutionGen, old.RunID, old.NodeID)
	if err != nil {
		return NodeRun{}, false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return NodeRun{}, false, err
	}
	if n != 1 {
		return NodeRun{}, false, ErrWorkflowNodeRunNotActionable
	}
	_, err = appendWorkflowRunEventTx(ctx, tx, WorkflowRunEvent{RunID: old.RunID, Type: WorkflowEventNodeQueued, NodeID: old.NodeID, NodeRunID: old.ID, Attempt: old.Attempt, Payload: map[string]any{"status": NodeRunQueued, "reopen": true, "execution_gen": next.ExecutionGen, "binding_version": next.BindingVersion}, CreatedAt: now})
	if err != nil {
		return NodeRun{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return NodeRun{}, false, err
	}
	return next, true, nil
}
