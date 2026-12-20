package kanban

// 从 task_store_workflow_comments.go 拆出：留言可投递的 workflow 节点解析
// （run 绑定判定 + 活动 Agent RunflowNode 读取）。仅为守 500 行硬线，仅移动代码，
// 语义不变；绑定判定与投递入口仍留在原文件。

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// runflowIDForTaskTx returns the workflow run bound to the task, or empty
// for a legacy task. Only the explicit engine binding counts: a historical run
// row must never resurrect a task that is not running on the workflow engine.
func runflowIDForTaskTx(ctx context.Context, tx *sql.Tx, taskID string) (string, error) {
	var engine, runID string
	err := tx.QueryRowContext(ctx, `SELECT engine, workflow_run_id FROM task_execution_engines WHERE task_id=?`, taskID).Scan(&engine, &runID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if engine != EngineWorkflow {
		return "", nil
	}
	return strings.TrimSpace(runID), nil
}

// activeWorkflowAgentNodesTx lists agent RunflowNodes currently running for a run.
// A node whose session is not bound yet is still active (it is between claim
// and the external turn), so callers must not treat "one active, no session"
// as "zero active": that would start a new phase while a turn is being set up.
func activeWorkflowAgentNodesTx(ctx context.Context, tx *sql.Tx, runID string) ([]RunflowNode, error) {
	if strings.TrimSpace(runID) == "" {
		return nil, nil
	}
	var graphJSON string
	if err := tx.QueryRowContext(ctx, `SELECT graph_json FROM workflow_runs WHERE id=?`, runID).Scan(&graphJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	graph, err := unmarshalWorkflowJSON[WorkflowDefinition](graphJSON)
	if err != nil {
		return nil, err
	}
	agentIDs := workflowAgentNodeIDs(graph)
	rows, err := tx.QueryContext(ctx,
		`SELECT id,run_id,node_id,loop_path,iteration,attempt,session_key,status FROM workflow_node_runs WHERE run_id=? AND status=? ORDER BY created_at,id`,
		runID, RunflowNodeRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunflowNode
	for rows.Next() {
		var n RunflowNode
		if err := rows.Scan(&n.ID, &n.RunID, &n.NodeID, &n.LoopPath, &n.Iteration, &n.Attempt, &n.SessionKey, &n.Status); err != nil {
			return nil, err
		}
		if !agentIDs[n.NodeID] {
			continue
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func containsRunflowNode(nodes []RunflowNode, id string) (RunflowNode, bool) {
	for _, n := range nodes {
		if n.ID == id {
			return n, true
		}
	}
	return RunflowNode{}, false
}

// ActiveWorkflowAgentRunflowNodes is the read-side view used by the post-node
// convergence check. Same filtering rule as the transaction helper: running,
// kind=agent. Session binding may still be empty.
func (s *TaskStore) ActiveWorkflowAgentRunflowNodes(ctx context.Context, runID string) ([]RunflowNode, error) {
	if strings.TrimSpace(runID) == "" {
		return nil, nil
	}
	run, err := s.RunflowByID(ctx, runID)
	if err != nil {
		return nil, err
	}
	agentIDs := workflowAgentNodeIDs(run.Graph)
	rows, err := s.db.QueryContext(ctx,
		`SELECT id,run_id,node_id,loop_path,iteration,attempt,session_key,status FROM workflow_node_runs WHERE run_id=? AND status=? ORDER BY created_at,id`,
		runID, RunflowNodeRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunflowNode
	for rows.Next() {
		var n RunflowNode
		if err := rows.Scan(&n.ID, &n.RunID, &n.NodeID, &n.LoopPath, &n.Iteration, &n.Attempt, &n.SessionKey, &n.Status); err != nil {
			return nil, err
		}
		if !agentIDs[n.NodeID] {
			continue
		}
		out = append(out, n)
	}
	return out, rows.Err()
}
