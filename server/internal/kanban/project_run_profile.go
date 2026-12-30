package kanban

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

func projectGuardRunBindingTx(ctx context.Context, tx *sql.Tx, run *Runflow) error {
	id, err := runflowIDForTaskTx(ctx, tx, run.TaskID)
	if err != nil {
		return err
	}
	if id == "" || id != run.ID {
		return ErrRunConflict
	}
	return nil
}

func projectSaveRunConfig(ctx context.Context, store *TaskStore, run *Runflow, graph WorkflowDefinition) error {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = projectGuardRunBindingTx(ctx, tx, run); err != nil {
		return err
	}
	rows, err := listRunflowNodes(ctx, tx, run.ID)
	if err != nil {
		return err
	}
	if err = projectValidateRunEdit(run, graph, rows); err != nil {
		return err
	}
	if err = projectStageProfilesTx(ctx, tx, run.Graph, graph, rows); err != nil {
		return err
	}
	if err = recordProjectEffect(ctx, tx, run.TaskID, run.ID, "control_run"); err != nil {
		return err
	}
	run.Graph = cloneGraph(graph)
	if err = store.saveRunflowTx(ctx, tx, run); err != nil {
		return err
	}
	return tx.Commit()
}

type projectRunEditKey struct{}

func projectStageProfilesTx(ctx context.Context, tx *sql.Tx, old, graph WorkflowDefinition, rows []RunflowNode) error {
	changed := editedRunflowNodeIDs(old, graph)
	for _, row := range rows {
		if !changed[row.NodeID] {
			continue
		}
		node, ok := graph.node(row.NodeID)
		if !ok || node.Kind != NodeKindAgent {
			continue
		}
		resolved, basis, err := ResolveWorkflowNodeConnector(graph.AgentProfileFor(node), node)
		if err != nil {
			return err
		}
		prev, _ := old.node(row.NodeID)
		before, after := old.AgentProfileFor(prev), graph.AgentProfileFor(node)
		if before.Agent == after.Agent && before.Model == after.Model {
			// Effort belongs to the graph. Do not reset a frozen fallback.
			continue
		}
		if row.SessionKey != "" && row.Agent == "" {
			return fmt.Errorf("%w: session adapter is unknown", ErrRunflowNodeNotActionable)
		}
		if !workflowNodeUnsent(row) {
			if _, err = appendRunflowEventTx(ctx, tx, RunflowEvent{RunID: row.RunID, NodeID: row.NodeID, RunflowNodeID: row.ID, Type: nodeProfileStaged, Payload: map[string]any{"execution_gen": row.ExecutionGen, "agent": resolved.Agent, "model": resolved.Model}, CreatedAt: time.Now().UTC()}); err != nil {
				return err
			}
			continue
		}
		session, binding := row.SessionKey, row.BindingVersion
		input := cloneWorkflowOutput(row.Input)
		if session != "" && row.Agent != "" && row.Agent != resolved.Agent {
			if input == nil {
				input = map[string]any{}
			}
			input[workflowNodeSessionModeKey] = RouterSessionModeNew
			session, binding = "", binding+1
		}
		raw, err := marshalWorkflowJSON(input)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE runflow_nodes SET agent=?, model=?, capability_basis=?, session_key=?, binding_version=?, input_json=? WHERE id=? AND status=? AND execution_gen=? AND binding_version=? AND session_key=?`+unsentNodeGuard, resolved.Agent, resolved.Model, basis, session, binding, raw, row.ID, row.Status, row.ExecutionGen, row.BindingVersion, row.SessionKey)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrRunConflict
		}
	}
	return nil
}

const nodeProfileStaged = "node_profile_staged"

// A queued attempt has its selection on the row already. A finished or live
// attempt keeps its frozen selection until that exact generation is reopened.
func stagedNodeProfile(ctx context.Context, q queryRower, row RunflowNode) (bool, error) {
	var staged bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runflow_events
        WHERE run_id=? AND node_run_id=? AND type=? AND json_extract(payload_json,'$.execution_gen')=?)`,
		row.RunID, row.ID, nodeProfileStaged, row.ExecutionGen).Scan(&staged)
	return staged, err
}

func projectStagedAdapterChange(ctx context.Context, store *TaskStore, run *Runflow, row RunflowNode) (bool, error) {
	if staged, err := stagedNodeProfile(ctx, store.db, row); err != nil || !staged {
		return false, err
	}
	node, ok := run.Graph.node(row.NodeID)
	if !ok {
		return false, ErrRunflowNodeNotActionable
	}
	resolved, _, err := ResolveWorkflowNodeConnector(run.Graph.AgentProfileFor(node), node)
	if err != nil {
		return false, err
	}
	return row.Agent != "" && !strings.EqualFold(row.Agent, resolved.Agent), nil
}

func projectDefaultNodeSessionMode(ctx context.Context, store *TaskStore, run *Runflow, row RunflowNode) (string, error) {
	changed, err := projectStagedAdapterChange(ctx, store, run, row)
	if err != nil {
		return "", err
	}
	if changed || strings.TrimSpace(row.SessionKey) == "" {
		return RouterSessionModeNew, nil
	}
	return RouterSessionModeContinue, nil
}
