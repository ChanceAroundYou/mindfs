package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"time"
)

// Reopen the logical node in place. Advancing the generation fences callbacks
// from the completed execution even if its session is reused.
func (s *TaskStore) requeueNode(ctx context.Context, source *Runflow, old, next RunflowNode, answerID string) (RunflowNode, bool, error) {
	switch old.Status {
	case RunflowNodePending, RunflowNodeSuccess, RunflowNodeFail, RunflowNodeSkipped, RunflowNodeCancelled:
	default:
		return RunflowNode{}, false, ErrRunflowNodeNotActionable
	}
	next.ExecutionGen = old.ExecutionGen + 1

	input, err := marshalWorkflowJSON(next.Input)
	if err != nil {
		return RunflowNode{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RunflowNode{}, false, err
	}
	defer tx.Rollback()
	staged, err := stagedNodeProfile(ctx, tx, old)
	if err != nil {
		return RunflowNode{}, false, err
	}
	if staged {
		node, ok := source.Graph.node(old.NodeID)
		if !ok {
			return RunflowNode{}, false, ErrRunflowNodeNotActionable
		}
		resolved, basis, err := ResolveWorkflowNodeConnector(source.Graph.AgentProfileFor(node), node)
		if err != nil {
			return RunflowNode{}, false, err
		}
		if next.SessionKey != "" && old.Agent == "" {
			return RunflowNode{}, false, fmt.Errorf("%w: session adapter is unknown", ErrRunflowNodeNotActionable)
		}
		if next.SessionKey != "" && old.Agent != "" && old.Agent != resolved.Agent {
			return RunflowNode{}, false, fmt.Errorf("%w: adapter changed; select a new session", ErrRunflowNodeNotActionable)
		}
		next.Agent, next.Model, next.CapabilityBasis = resolved.Agent, resolved.Model, basis
	}
	now := time.Now().UTC()
	repair, correction := ctx.Value(projectRepairGuardKey{}) != nil, ctx.Value(projectCorrectionFactKey{}) != nil
	if repair || correction {
		var terminal bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM stop_scopes WHERE task_id=? AND terminal=1 AND state IN ('sealed','confirmed'))`, source.TaskID).Scan(&terminal); err != nil {
			return RunflowNode{}, false, err
		}
		if terminal {
			return RunflowNode{}, false, ErrRunflowNodeNotActionable
		}
		// The CAS clears output. Verify the evidence and any intervening wait first.
		current, err := scanRunflowNode(tx.QueryRowContext(ctx, "SELECT "+runflowNodeColumns+" FROM runflow_nodes WHERE id=?", old.ID))
		if err != nil {
			return RunflowNode{}, false, err
		}
		if current.Status != old.Status || current.PendingReason != old.PendingReason || !sameExecutionBinding(old, *current) || !reflect.DeepEqual(current.Output, old.Output) {
			return RunflowNode{}, false, ErrRunflowNodeNotActionable
		}
		if repair && old.Status == RunflowNodePending && (!projectDependencyBlocked(*current) || !current.FinishedAt.Equal(old.FinishedAt)) {
			return RunflowNode{}, false, ErrRunflowNodeNotActionable
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE runflow_nodes SET status=?,session_key=?,binding_version=?,execution_gen=?,agent=?,model=?,capability_basis=?,input_json=?,output_json='{}',pending_reason='',started_at='',finished_at='',not_before=?,updated_at=?
 WHERE id=? AND run_id=? AND node_id=? AND status=? AND session_key=? AND binding_version=? AND execution_gen=?`, RunflowNodePending, next.SessionKey, next.BindingVersion, next.ExecutionGen, next.Agent, next.Model, next.CapabilityBasis, input, next.NotBefore, now.Format(time.RFC3339Nano), old.ID, old.RunID, old.NodeID, old.Status, old.SessionKey, old.BindingVersion, old.ExecutionGen)
	if err != nil {
		return RunflowNode{}, false, err
	}
	// The UPDATE has acquired the writer lock. Roll it back if another
	// execution already consumed this activity, even several questions ago.
	if answerID != "" {
		id, err := answeredNodeID(ctx, tx, old.RunID, answerID)
		if err != nil {
			return RunflowNode{}, false, err
		}
		if id != "" {
			if id != old.ID {
				return RunflowNode{}, false, ErrWorkflowNodeAnswerNotActionable
			}
			if err := tx.Rollback(); err != nil {
				return RunflowNode{}, false, err
			}
			prior, err := s.RunflowNodeByID(ctx, id)
			return prior, false, err
		}
	}
	n, err := res.RowsAffected()
	if err != nil {
		return RunflowNode{}, false, err
	}
	if n != 1 {
		if old.Status != RunflowNodeSuccess && answerID == "" {
			current, err := scanRunflowNode(tx.QueryRowContext(ctx, `SELECT `+runflowNodeColumns+` FROM runflow_nodes WHERE id=?`, old.ID))
			if err != nil {
				return RunflowNode{}, false, err
			}
			if current.ExecutionGen == next.ExecutionGen && current.Status == RunflowNodePending && current.PendingReason == "" && current.BindingVersion == next.BindingVersion && current.SessionKey == next.SessionKey {
				return *current, false, nil
			}
		}

		return RunflowNode{}, false, ErrRunflowNodeNotActionable
	}
	if repair || correction {
		if err := guardProjectRepairFactTx(ctx, tx, source, old, now); err != nil {
			return RunflowNode{}, false, err
		}
	}
	if repair {
		if err := recordProjectEffect(ctx, tx, source.TaskID, source.ID, "request_repair"); err != nil {
			return RunflowNode{}, false, err
		}
		if err := guardProjectRepairTx(ctx, tx, source, old, now); err != nil {
			return RunflowNode{}, false, err
		}
	}
	if correction {
		if _, err := endWorkflowQuestionAsks(ctx, tx, old.ID, "workflow node left awaiting answer", now.Format(pendingAskTimeLayout)); err != nil {
			return RunflowNode{}, false, err
		}
		if err := guardProjectCorrectionRequeueTx(ctx, tx, source, now); err != nil {
			return RunflowNode{}, false, err
		}
		if err := recordProjectEffect(ctx, tx, source.TaskID, source.ID, "control_node"); err != nil {
			return RunflowNode{}, false, err
		}
	}
	if repair || correction {
		reason := "project_resume"
		if repair {
			reason = "project_repair"
		}
		if err := appendProjectRetriedTx(ctx, tx, old, next, reason, now); err != nil {
			return RunflowNode{}, false, err
		}
	}
	current, err := scanRunflow(tx.QueryRowContext(ctx, `SELECT `+runflowColumns+` FROM runflows WHERE id=?`, old.RunID))
	if err != nil {
		return RunflowNode{}, false, err
	}
	if current.GraphHash != source.GraphHash || current.TaskID != source.TaskID {
		return RunflowNode{}, false, ErrRunConflict
	}
	if current.NodeStates == nil {
		current.NodeStates = map[string]string{}
	}
	current.NodeStates[old.NodeID] = RunflowNodePending
	delete(current.NodeOutputs, old.NodeID)
	if err := s.saveRunflowTx(ctx, tx, current); err != nil {
		return RunflowNode{}, false, err
	}
	_, err = appendRunflowEventTx(ctx, tx, RunflowEvent{
		RunID: old.RunID, Type: WorkflowEventNodeQueued, NodeID: old.NodeID, RunflowNodeID: old.ID,
		Payload: map[string]any{
			"status": RunflowNodePending, "reopen": old.Status == RunflowNodeSuccess,
			"previous_model": old.Model, "previous_session_key": old.SessionKey, "previous_status": old.Status, "previous_output": old.Output,
			"answer_activity_id": answerID, "execution_gen": next.ExecutionGen, "binding_version": next.BindingVersion,
		}, CreatedAt: now})
	if err != nil {
		return RunflowNode{}, false, err
	}
	saved, err := scanRunflowNode(tx.QueryRowContext(ctx, `SELECT `+runflowNodeColumns+` FROM runflow_nodes WHERE id=?`, old.ID))
	if err != nil {
		return RunflowNode{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return RunflowNode{}, false, err
	}
	return *saved, true, nil
}

func answeredNodeID(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, runID, activityID string) (string, error) {
	var id string
	err := q.QueryRowContext(ctx, `SELECT node_run_id FROM runflow_events WHERE run_id=? AND type IN (?,?) AND json_extract(payload_json,'$.answer_activity_id')=? LIMIT 1`, runID, WorkflowEventNodeQueued, WorkflowEventNodeRetried, activityID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// advanceLoopNodeTx rotates the cursor on an existing loop child. A nil
// result means first creation or replay of the same iteration (normal claim).
func advanceLoopNodeTx(ctx context.Context, tx *sql.Tx, n *RunflowNode, input, output, started, finished, stamp string) (sql.Result, error) {
	if n.LoopPath == "" {
		return nil, nil
	}
	old, err := scanRunflowNode(tx.QueryRowContext(ctx, `SELECT `+runflowNodeColumns+` FROM runflow_nodes WHERE run_id=? AND node_id=? AND loop_path=? ORDER BY iteration DESC LIMIT 1`, n.RunID, n.NodeID, n.LoopPath))
	if errors.Is(err, ErrRunflowNodeNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if old.Iteration == n.Iteration {
		return nil, nil
	}
	if old.Iteration > n.Iteration || old.Status != RunflowNodeSuccess && old.Status != RunflowNodeSkipped {
		return nil, ErrRunConflict
	}
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT loop_state_json FROM runflows WHERE id=?`, n.RunID).Scan(&raw); err != nil {
		return nil, err
	}
	loops, err := unmarshalWorkflowJSON[map[string]*LoopState](raw)
	if err != nil {
		return nil, err
	}
	if cursor := loops[n.LoopPath]; cursor == nil || cursor.Iteration != n.Iteration {
		return nil, ErrRunConflict
	}
	res, err := tx.ExecContext(ctx, `UPDATE runflow_nodes SET iteration=?,execution_gen=execution_gen+1,status=?,input_json=?,output_json=?,started_at=?,finished_at=?,not_before='',updated_at=? WHERE id=? AND iteration=? AND execution_gen=? AND binding_version=? AND status=?`, n.Iteration, n.Status, input, output, started, finished, stamp, old.ID, old.Iteration, old.ExecutionGen, old.BindingVersion, old.Status)
	if err != nil {
		return nil, err
	}
	if count, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if count != 1 {
		return nil, ErrRunConflict
	}
	_, err = appendRunflowEventTx(ctx, tx, RunflowEvent{RunID: n.RunID, NodeID: n.NodeID, RunflowNodeID: old.ID, Type: WorkflowEventNodeRequeued, Payload: map[string]any{"reason": "loop_iteration", "iteration": n.Iteration, "previous_iteration": old.Iteration, "previous_output": old.Output, "previous_status": old.Status, "execution_gen": old.ExecutionGen + 1}})
	if err != nil {
		return nil, err
	}
	current, err := scanRunflowNode(tx.QueryRowContext(ctx, `SELECT `+runflowNodeColumns+` FROM runflow_nodes WHERE id=?`, old.ID))
	if err != nil {
		return nil, err
	}
	*n = *current
	return res, nil
}
