package kanban

import (
	"context"
	"database/sql"
	"strings"
)

// ProjectSessionReviewWorkerBinding resolves an exact session key against the
// local task ledger. found is true for historical as well as current worker
// bindings; active is true only when one current running binding owns it.
func (s *Service) ProjectSessionReviewWorkerBinding(ctx context.Context, rootID, sessionKey string) (taskID string, node RunflowNode, found, active bool, err error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return "", RunflowNode{}, false, false, err
	}
	rows, err := store.db.QueryContext(ctx, `SELECT `+runflowNodeColumnsQualified+`
 FROM runflow_nodes nr JOIN runflows wr ON wr.id=nr.run_id
 JOIN tasks t ON t.id=wr.task_id AND t.root_id=?
	WHERE nr.session_key=? ORDER BY nr.updated_at DESC, nr.id DESC`, rootID, strings.TrimSpace(sessionKey))
	if err != nil {
		return "", RunflowNode{}, false, false, err
	}
	var candidates []RunflowNode
	for rows.Next() {
		candidate, scanErr := scanRunflowNode(rows)
		if scanErr != nil {
			rows.Close()
			return "", RunflowNode{}, false, false, scanErr
		}
		candidates = append(candidates, *candidate)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", RunflowNode{}, len(candidates) > 0, false, err
	}
	if err := rows.Close(); err != nil {
		return "", RunflowNode{}, len(candidates) > 0, false, err
	}
	found = len(candidates) > 0
	activeCount := 0
	for _, candidate := range candidates {
		var candidateTask string
		if err := store.db.QueryRowContext(ctx, `SELECT task_id FROM runflows WHERE id=?`, candidate.RunID).Scan(&candidateTask); err != nil {
			return "", RunflowNode{}, found, false, err
		}
		if candidate.Status != RunflowNodeRunning {
			continue
		}
		task, err := store.GetTask(ctx, candidateTask)
		if err != nil || task.Status != StatusRunning || task.ArchivedAt != "" {
			continue
		}
		bound, err := store.BoundRunflowID(ctx, candidateTask)
		if err != nil || bound != candidate.RunID {
			continue
		}
		activeCount++
		taskID, node = candidateTask, candidate
	}
	return taskID, node, found, activeCount == 1, nil
}

func sameProjectSessionReviewOrigin(row, want ProjectSessionReview, in ProjectSessionReviewReply) bool {
	return row.RequestID == want.RequestID && row.RequestID == in.RequestID &&
		row.AccountID == want.AccountID && row.AccountID == in.AccountID &&
		row.NodeID == want.NodeID && row.NodeID == in.NodeID &&
		row.RootID == want.RootID && row.ProjectID == want.ProjectID && row.SessionKey == in.SessionKey &&
		row.TaskID == in.TaskID && row.ProjectRootInstance == want.ProjectRootInstance &&
		row.ProjectRevision == want.ProjectRevision && row.ProjectOwnerID == want.ProjectOwnerID &&
		row.ProjectMainSessionKey == want.ProjectMainSessionKey && row.WorkerRunID == want.WorkerRunID &&
		row.WorkerNodeID == want.WorkerNodeID && row.ExecutionGen == want.ExecutionGen &&
		row.BindingVersion == want.BindingVersion && row.DeliveryState != "" && want.DeliveryState != ""
}

func projectReviewWorkerCurrentTx(ctx context.Context, tx *sql.Tx, row ProjectSessionReview) bool {
	var sessionKey, nodeStatus, runTaskID, taskStatus, archivedAt, engine, boundRunID string
	var bindingVersion, executionGen int64
	err := tx.QueryRowContext(ctx, `SELECT nr.session_key,nr.status,nr.binding_version,nr.execution_gen,
 wr.task_id,t.status,t.archived_at,COALESCE(e.engine,''),COALESCE(e.runflow_id,'')
 FROM runflow_nodes nr JOIN runflows wr ON wr.id=nr.run_id
 JOIN tasks t ON t.id=wr.task_id LEFT JOIN task_execution_engines e ON e.task_id=t.id
	WHERE nr.id=? AND nr.run_id=? AND t.root_id=?`, row.WorkerNodeID, row.WorkerRunID, row.RootID).Scan(
		&sessionKey, &nodeStatus, &bindingVersion, &executionGen, &runTaskID,
		&taskStatus, &archivedAt, &engine, &boundRunID)
	return err == nil && row.TaskID != "" && runTaskID == row.TaskID && sessionKey == row.SessionKey &&
		nodeStatus == RunflowNodeRunning && taskStatus == StatusRunning && archivedAt == "" &&
		engine == EngineWorkflow && boundRunID == row.WorkerRunID &&
		bindingVersion == row.BindingVersion && executionGen == row.ExecutionGen
}
