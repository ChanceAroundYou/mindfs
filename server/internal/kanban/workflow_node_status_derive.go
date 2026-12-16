package kanban

import (
	"context"
	"fmt"
)

// DerivedNodeStatus represents the status derived from Worker state.
type DerivedNodeStatus struct {
	NodeRunID string `json:"node_run_id"`
	Status    string `json:"status"` // running/idle/waiting/stopped/terminated
	Detail    string `json:"detail"`
}

// DeriveNodeStatus derives node status from Worker state.
func (s *TaskStore) DeriveNodeStatus(ctx context.Context, nodeRunID string) (*DerivedNodeStatus, error) {
	// Get the node run
	row := s.db.QueryRowContext(ctx,
		`SELECT n.id, n.task_id, n.node_id, n.status
		 FROM workflow_node_runs n
		 WHERE n.id = ?`,
		nodeRunID,
	)

	var nodeRunID_, taskID, nodeID, nodeStatus string
	if err := row.Scan(&nodeRunID_, &taskID, &nodeID, &nodeStatus); err != nil {
		return nil, fmt.Errorf("get node run: %w", err)
	}

	// Get active worker
	worker, err := s.GetActiveWorker(ctx, taskID, nodeID)
	if err != nil {
		return nil, fmt.Errorf("get active worker: %w", err)
	}

	if worker == nil {
		// No active worker - derive from node status
		switch nodeStatus {
		case "running":
			return &DerivedNodeStatus{
				NodeRunID: nodeRunID,
				Status:    "terminated",
				Detail:    "节点运行中但无活跃 Worker",
			}, nil
		case "waiting_user":
			return &DerivedNodeStatus{
				NodeRunID: nodeRunID,
				Status:    "waiting",
				Detail:    "节点等待用户答复",
			}, nil
		default:
			return &DerivedNodeStatus{
				NodeRunID: nodeRunID,
				Status:    nodeStatus,
				Detail:    "",
			}, nil
		}
	}

	// Derive from worker state
	switch worker.Status {
	case "starting":
		return &DerivedNodeStatus{
			NodeRunID: nodeRunID,
			Status:    "running",
			Detail:    "Worker 启动中",
		}, nil
	case "running":
		// Check if worker has queued messages
		hasQueue, _ := s.workerHasQueuedMessages(ctx, worker.ID)
		if hasQueue {
			return &DerivedNodeStatus{
				NodeRunID: nodeRunID,
				Status:    "idle",
				Detail:    "Worker 空闲，有待消费消息",
			}, nil
		}
		return &DerivedNodeStatus{
			NodeRunID: nodeRunID,
			Status:    "running",
			Detail:    "Worker 运行中",
		}, nil
	case "idle":
		return &DerivedNodeStatus{
			NodeRunID: nodeRunID,
			Status:    "idle",
			Detail:    "Worker 空闲",
		}, nil
	case "stopped":
		return &DerivedNodeStatus{
			NodeRunID: nodeRunID,
			Status:    "stopped",
			Detail:    "Worker 已停止",
		}, nil
	case "terminated":
		return &DerivedNodeStatus{
			NodeRunID: nodeRunID,
			Status:    "terminated",
			Detail:    "Worker 已结束",
		}, nil
	default:
		return &DerivedNodeStatus{
			NodeRunID: nodeRunID,
			Status:    nodeStatus,
			Detail:    fmt.Sprintf("未知 Worker 状态: %s", worker.Status),
		}, nil
	}
}

// workerHasQueuedMessages checks if a worker has queued messages.
func (s *TaskStore) workerHasQueuedMessages(ctx context.Context, workerID string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM workflow_worker_queue
		 WHERE worker_id = ? AND status = 'queued'`,
		workerID,
	).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// BatchDeriveNodeStatus derives status for multiple nodes.
func (s *TaskStore) BatchDeriveNodeStatus(ctx context.Context, nodeRunIDs []string) (map[string]*DerivedNodeStatus, error) {
	result := make(map[string]*DerivedNodeStatus)
	for _, nodeRunID := range nodeRunIDs {
		status, err := s.DeriveNodeStatus(ctx, nodeRunID)
		if err != nil {
			continue // Skip failed derivations
		}
		result[nodeRunID] = status
	}
	return result, nil
}