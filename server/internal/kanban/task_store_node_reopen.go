package kanban

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Reopen the logical node in place. Advancing the generation fences callbacks
// from the completed execution even if its session is reused.
func (s *TaskStore) requeueNode(ctx context.Context, source *WorkflowRun, old, next NodeRun, answerID string) (NodeRun, bool, error) {
	switch old.Status {
	case NodeRunPending, NodeRunSuccess, NodeRunFail, NodeRunUnknown, NodeRunSkipped, NodeRunWaitingUser, NodeRunCancelled:
	default:
		return NodeRun{}, false, ErrWorkflowNodeRunNotActionable
	}
	next.ExecutionGen = old.ExecutionGen + 1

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
	res, err := tx.ExecContext(ctx, `UPDATE workflow_node_runs SET status=?,session_key=?,binding_version=?,execution_gen=?,model=?,input_json=?,output_json='{}',started_at='',finished_at='',not_before=?,updated_at=?
 WHERE id=? AND run_id=? AND node_id=? AND status=? AND session_key=? AND binding_version=? AND execution_gen=? AND attempt=(SELECT MAX(attempt) FROM workflow_node_runs WHERE run_id=? AND node_id=? AND loop_path=? AND iteration=?)`, NodeRunQueued, next.SessionKey, next.BindingVersion, next.ExecutionGen, next.Model, input, next.NotBefore, now.Format(time.RFC3339Nano), old.ID, old.RunID, old.NodeID, old.Status, old.SessionKey, old.BindingVersion, old.ExecutionGen, old.RunID, old.NodeID, old.LoopPath, old.Iteration)
	if err != nil {
		return NodeRun{}, false, err
	}
	// The UPDATE has acquired the writer lock. Roll it back if another
	// execution already consumed this activity, even several questions ago.
	if answerID != "" {
		id, err := answeredNodeID(ctx, tx, old.RunID, answerID)
		if err != nil {
			return NodeRun{}, false, err
		}
		if id != "" {
			if id != old.ID {
				return NodeRun{}, false, ErrWorkflowNodeAnswerNotActionable
			}
			if err := tx.Rollback(); err != nil {
				return NodeRun{}, false, err
			}
			prior, err := s.WorkflowNodeRunByID(ctx, id)
			return prior, false, err
		}
	}
	n, err := res.RowsAffected()
	if err != nil {
		return NodeRun{}, false, err
	}
	if n != 1 {
		if old.Status != NodeRunSuccess && answerID == "" {
			current, err := scanWorkflowNodeRun(tx.QueryRowContext(ctx, `SELECT `+workflowNodeRunColumns+` FROM workflow_node_runs WHERE id=?`, old.ID))
			if err != nil {
				return NodeRun{}, false, err
			}
			if current.ExecutionGen == next.ExecutionGen && current.Status == NodeRunQueued && current.BindingVersion == next.BindingVersion && current.SessionKey == next.SessionKey {
				return *current, false, nil
			}
		}

		return NodeRun{}, false, ErrWorkflowNodeRunNotActionable
	}
	current, err := scanWorkflowRun(tx.QueryRowContext(ctx, `SELECT `+workflowRunColumns+` FROM workflow_runs WHERE id=?`, old.RunID))
	if err != nil {
		return NodeRun{}, false, err
	}
	if current.GraphHash != source.GraphHash || current.TaskID != source.TaskID {
		return NodeRun{}, false, ErrRunConflict
	}
	if current.NodeStates == nil {
		current.NodeStates = map[string]string{}
	}
	current.NodeStates[old.NodeID] = NodeRunPending
	delete(current.NodeOutputs, old.NodeID)
	if err := s.saveWorkflowRunTx(ctx, tx, current); err != nil {
		return NodeRun{}, false, err
	}
	_, err = appendWorkflowRunEventTx(ctx, tx, WorkflowRunEvent{
		RunID: old.RunID, Type: WorkflowEventNodeQueued, NodeID: old.NodeID, NodeRunID: old.ID, Attempt: old.Attempt,
		Payload: map[string]any{
			"status": NodeRunQueued, "reopen": old.Status == NodeRunSuccess,
			"previous_session_key": old.SessionKey, "previous_status": old.Status, "previous_output": old.Output,
			"answer_activity_id": answerID, "execution_gen": next.ExecutionGen, "binding_version": next.BindingVersion,
		}, CreatedAt: now})
	if err != nil {
		return NodeRun{}, false, err
	}
	saved, err := scanWorkflowNodeRun(tx.QueryRowContext(ctx, `SELECT `+workflowNodeRunColumns+` FROM workflow_node_runs WHERE id=?`, old.ID))
	if err != nil {
		return NodeRun{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return NodeRun{}, false, err
	}
	return *saved, true, nil
}

func answeredNodeID(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, runID, activityID string) (string, error) {
	var id string
	err := q.QueryRowContext(ctx, `SELECT node_run_id FROM workflow_run_events WHERE run_id=? AND type IN (?,?) AND json_extract(payload_json,'$.answer_activity_id')=? LIMIT 1`, runID, WorkflowEventNodeQueued, WorkflowEventNodeRetried, activityID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}
