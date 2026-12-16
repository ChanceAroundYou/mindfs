package kanban

import (
	"context"
	"fmt"
	"time"
)

// CheckNodeBindingTimeout checks for nodes stuck in 'running' without session_key.
// Returns nodes that exceeded the binding budget.
func (s *TaskStore) CheckNodeBindingTimeout(ctx context.Context, budgetSeconds int) ([]string, error) {
	budget := time.Duration(budgetSeconds) * time.Second
	cutoff := time.Now().Add(-budget)

	rows, err := s.db.QueryContext(ctx,
		`SELECT id
		 FROM workflow_node_runs
		 WHERE status = 'running'
		 AND (session_key = '' OR session_key IS NULL)
		 AND started_at < ?`,
		cutoff.Format(time.RFC3339),
	)
	if err != nil {
		return nil, fmt.Errorf("check binding timeout: %w", err)
	}
	defer rows.Close()

	var timeoutNodeIDs []string
	for rows.Next() {
		var nodeID string
		if err := rows.Scan(&nodeID); err != nil {
			continue
		}
		timeoutNodeIDs = append(timeoutNodeIDs, nodeID)
	}

	return timeoutNodeIDs, nil
}

// MarkNodeBindingTimeout marks a node as failed due to binding timeout.
func (s *TaskStore) MarkNodeBindingTimeout(ctx context.Context, nodeRunID string) error {
	now := time.Now()

	_, err := s.db.ExecContext(ctx,
		`UPDATE workflow_node_runs
		 SET status = 'fail', output_json = ?, updated_at = ?
		 WHERE id = ?`,
		`{"reason": "binding_timeout", "detail": "节点运行超过预算仍未创建会话"}`,
		now.Format(time.RFC3339),
		nodeRunID,
	)
	if err != nil {
		return fmt.Errorf("mark binding timeout: %w", err)
	}

	return nil
}

// AutoRequeueNode attempts to requeue a failed node (max 2 retries).
func (s *TaskStore) AutoRequeueNode(ctx context.Context, nodeRunID string) (bool, error) {
	// Check retry count
	var retryCount int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM workflow_node_runs
		 WHERE task_id = (SELECT task_id FROM workflow_node_runs WHERE id = ?)
		 AND node_id = (SELECT node_id FROM workflow_node_runs WHERE id = ?)
		 AND status IN ('fail', 'cancelled')`,
		nodeRunID, nodeRunID,
	).Scan(&retryCount)
	if err != nil {
		return false, fmt.Errorf("count retries: %w", err)
	}

	// Max 2 retries
	if retryCount >= 2 {
		return false, nil // Already exceeded retry budget
	}

	// Create new attempt
	now := time.Now()
	newAttemptID := nodeRunID + ":retry" + time.Now().Format("150405")

	_, err = s.db.ExecContext(ctx,
		`INSERT INTO workflow_node_runs (id, task_id, node_id, attempt, status, started_at, updated_at)
		 VALUES (?, (SELECT task_id FROM workflow_node_runs WHERE id = ?),
		         (SELECT node_id FROM workflow_node_runs WHERE id = ?),
		         (SELECT attempt + 1 FROM workflow_node_runs WHERE id = ?),
		         'queued', ?, ?)`,
		newAttemptID, nodeRunID, nodeRunID, nodeRunID,
		now.Format(time.RFC3339), now.Format(time.RFC3339),
	)
	if err != nil {
		return false, fmt.Errorf("create requeue attempt: %w", err)
	}

	return true, nil
}