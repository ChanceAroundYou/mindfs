package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// WorkflowNodeTransition is one node reaching a terminal state without an
// external agent turn (condition, notify, skip, or a config error). The RunflowNode,
// the run rollup (states/outputs/routes) and the ledger event commit in one
// transaction: condition routes in particular must never be persisted apart
// from the condition's terminal event, or a crash would let both branches run.
type WorkflowNodeTransition struct {
	RunflowNode  RunflowNode
	EventType    string
	EventPayload map[string]any
	// Route is the condition route selected by this transition.
	Route string
	// Activity is an optional correlated activity written in the same tx.
	Activity *TaskActivity
}

// CommitWorkflowNodeTransition writes a terminal internal-node transition. The
// RunflowNode unique key makes it idempotent: a lost insert returns the persisted
// row with won=false and changes nothing else.
func (s *TaskStore) CommitWorkflowNodeTransition(ctx context.Context, run *Runflow, tr WorkflowNodeTransition) (RunflowNode, bool, error) {
	if run == nil {
		return RunflowNode{}, false, errors.New("workflow run required")
	}
	n := tr.RunflowNode
	if strings.TrimSpace(n.ID) == "" || n.RunID != run.ID || strings.TrimSpace(n.NodeID) == "" {
		return RunflowNode{}, false, fmt.Errorf("node run %q does not belong to run %s", n.ID, run.ID)
	}
	if n.Attempt < 1 {
		return RunflowNode{}, false, errors.New("workflow node run attempt must be >= 1")
	}
	switch n.Status {
	case RunflowNodeSuccess, RunflowNodeFail, RunflowNodeWaitingUser, RunflowNodeUnknown, RunflowNodeSkipped:
	default:
		return RunflowNode{}, false, fmt.Errorf("invalid internal workflow node terminal status %q", n.Status)
	}
	if strings.TrimSpace(tr.EventType) == "" {
		return RunflowNode{}, false, errors.New("workflow transition event type required")
	}
	now := time.Now().UTC()
	if n.StartedAt.IsZero() {
		n.StartedAt = now
	}
	if n.FinishedAt.IsZero() {
		n.FinishedAt = now
	}
	input, err := marshalWorkflowJSON(n.Input)
	if err != nil {
		return RunflowNode{}, false, err
	}
	output, err := marshalWorkflowJSON(n.Output)
	if err != nil {
		return RunflowNode{}, false, err
	}
	stamp := now.Format(time.RFC3339Nano)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RunflowNode{}, false, err
	}
	defer tx.Rollback()
	res, err := advanceLoopNodeTx(ctx, tx, &n, input, output, n.StartedAt.UTC().Format(time.RFC3339Nano), n.FinishedAt.UTC().Format(time.RFC3339Nano), stamp)
	if err != nil {
		return RunflowNode{}, false, err
	}
	if res == nil && n.ExecutionGen > 0 && n.LoopPath == "" && run.NodeStates[n.NodeID] == RunflowNodePending {
		// 条件重算与重新选中的分支用原节点，投影的 revision CAS 失败时一并回滚。
		res, err = tx.ExecContext(ctx, `UPDATE workflow_node_runs SET status=?,input_json=?,output_json=?,started_at=?,finished_at=?,updated_at=?,execution_gen=? WHERE id=? AND run_id=? AND node_id=? AND execution_gen=? AND binding_version=? AND status IN (?,?,?,?)`, n.Status, input, output, n.StartedAt.UTC().Format(time.RFC3339Nano), n.FinishedAt.UTC().Format(time.RFC3339Nano), stamp, n.ExecutionGen, n.ID, n.RunID, n.NodeID, n.ExecutionGen-1, n.BindingVersion, RunflowNodeSkipped, RunflowNodeSuccess, RunflowNodeWaitingUser, RunflowNodeFail)
	} else if res == nil {
		res, err = tx.ExecContext(ctx,
			`INSERT INTO workflow_node_runs(id,run_id,node_id,loop_path,iteration,attempt,agent,model,session_key,status,input_json,output_json,started_at,finished_at,prev_attempt_id,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(run_id,node_id,loop_path,iteration,attempt) DO NOTHING`,
			n.ID, n.RunID, n.NodeID, n.LoopPath, n.Iteration, n.Attempt, n.Agent, n.Model, n.SessionKey, n.Status, input, output,
			n.StartedAt.UTC().Format(time.RFC3339Nano), n.FinishedAt.UTC().Format(time.RFC3339Nano), n.PrevAttemptID, stamp, stamp)
	}
	if err != nil {
		return RunflowNode{}, false, err
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return RunflowNode{}, false, err
	}
	if inserted != 1 {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			return RunflowNode{}, false, err
		}
		existing, err := s.RunflowNodeByKey(ctx, run.ID, n.NodeID, n.LoopPath, n.Iteration, n.Attempt)
		if err != nil {
			return RunflowNode{}, false, err
		}
		return existing, false, nil
	}

	states := cloneWorkflowStringMap(run.NodeStates)
	outputs := cloneWorkflowOutputMap(run.NodeOutputs)
	routes := cloneWorkflowStringMap(run.SelectedRoutes)
	// Inner loop nodes are per-iteration facts. They must never land in the
	// run-level projection: a second iteration would overwrite the first, and
	// a top-level node with the same id would be shadowed. Their history is the
	// previous_output snapshots on loop iteration events.
	if n.LoopPath == "" {
		states[n.NodeID] = n.Status
		if n.Output != nil {
			outputs[n.NodeID] = n.Output
		}
		if tr.Route != "" {
			routes[n.NodeID] = tr.Route
		}
	} else if n.Output == nil {
		n.Output = map[string]any{}
	}
	statesJSON, err := marshalWorkflowJSON(states)
	if err != nil {
		return RunflowNode{}, false, err
	}
	outputsJSON, err := marshalWorkflowJSON(outputs)
	if err != nil {
		return RunflowNode{}, false, err
	}
	routesJSON, err := marshalWorkflowJSON(routes)
	if err != nil {
		return RunflowNode{}, false, err
	}
	updated, err := tx.ExecContext(ctx,
		`UPDATE workflow_runs SET revision=revision+1,node_states_json=?,node_outputs_json=?,selected_routes_json=?,updated_at=? WHERE id=? AND revision=?`,
		statesJSON, outputsJSON, routesJSON, stamp, run.ID, run.Revision)
	if err != nil {
		return RunflowNode{}, false, err
	}
	changed, err := updated.RowsAffected()
	if err != nil {
		return RunflowNode{}, false, err
	}
	if changed != 1 {
		return RunflowNode{}, false, ErrRunConflict
	}

	if act := tr.Activity; act != nil {
		act.TaskID = run.TaskID
		// 广播按 RootID 分区；留空会让这张卡跨账户可见，重载后也认不回本 root。
		if act.RootID == "" {
			act.RootID = s.root.ID
		}
		if act.RunID == "" {
			act.RunID = run.ID
		}
		if act.RunflowNodeID == "" {
			act.RunflowNodeID = n.ID
		}
		if act.CreatedAt.IsZero() {
			act.CreatedAt = now
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO task_activities (id, task_id, root_id, type, author, role, body, workflow_choice, workflow_version_id, status, severity, class, payload_json, tool_use_id, run_id, node_run_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(task_id,id) DO NOTHING`,
			act.ID, act.TaskID, act.RootID, act.Type, act.Author, act.Role, act.Body, act.WorkflowChoice, act.WorkflowVersionID, act.Status, act.Severity, act.Class, act.PayloadJSON, act.ToolUseID, act.RunID, act.RunflowNodeID, act.CreatedAt.Format(time.RFC3339Nano)); err != nil {
			return RunflowNode{}, false, err
		}
	}

	payload := tr.EventPayload
	if payload == nil {
		payload = map[string]any{"status": n.Status}
	} else if _, ok := payload["status"]; !ok {
		payload["status"] = n.Status
	}
	if tr.Route != "" {
		payload["route"] = tr.Route
	}
	if _, err := appendRunflowEventTx(ctx, tx, RunflowEvent{
		RunID: run.ID, Type: tr.EventType, NodeID: n.NodeID, RunflowNodeID: n.ID,
		Attempt: n.Attempt, Payload: payload, CreatedAt: now,
	}); err != nil {
		return RunflowNode{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return RunflowNode{}, false, err
	}

	run.NodeStates = states
	run.NodeOutputs = outputs
	run.SelectedRoutes = routes
	run.Revision++
	run.UpdatedAt = now
	return n, true, nil
}

func cloneWorkflowStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneWorkflowOutputMap(in map[string]map[string]any) map[string]map[string]any {
	out := make(map[string]map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
