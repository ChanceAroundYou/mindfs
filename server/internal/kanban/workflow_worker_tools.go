package kanban

import (
	"context"
	"fmt"
	"time"
)

// ListWorkers lists all workers for a task (active and terminated).
func (s *TaskStore) ListWorkers(ctx context.Context, taskID string, includeHistory bool) ([]*Worker, error) {
	query := `SELECT id, task_id, node_id, attempt_id, session_key, agent_name, model, generation, status, process_id, process_pgid, worktree_path, created_at, updated_at, terminated_at
	 FROM workflow_workers
	 WHERE task_id = ?`
	if !includeHistory {
		query += ` AND status IN ('starting', 'running', 'idle')`
	}
	query += ` ORDER BY created_at`

	rows, err := s.db.QueryContext(ctx, query, taskID)
	if err != nil {
		return nil, fmt.Errorf("list workers: %w", err)
	}
	defer rows.Close()

	var workers []*Worker
	for rows.Next() {
		var w Worker
		var processID, processPGID *int
		var createdAt, updatedAt, terminatedAt *string

		if err := rows.Scan(&w.ID, &w.TaskID, &w.NodeID, &w.AttemptID, &w.SessionKey, &w.AgentName, &w.Model,
			&w.Generation, &w.Status, &processID, &processPGID, &w.WorktreePath,
			&createdAt, &updatedAt, &terminatedAt); err != nil {
			continue
		}

		if createdAt != nil {
			w.CreatedAt, _ = time.Parse(time.RFC3339, *createdAt)
		}
		if updatedAt != nil {
			w.UpdatedAt, _ = time.Parse(time.RFC3339, *updatedAt)
		}
		if terminatedAt != nil {
			t, _ := time.Parse(time.RFC3339, *terminatedAt)
			w.TerminatedAt = &t
		}
		w.ProcessID = processID
		w.ProcessPGID = processPGID

		workers = append(workers, &w)
	}

	return workers, nil
}

// InspectWorker returns detailed information about a worker.
func (s *TaskStore) InspectWorker(ctx context.Context, workerID string) (*Worker, error) {
	return s.GetWorker(ctx, workerID)
}

// SendToWorker sends a message to a worker with specified mode.
func (s *TaskStore) SendToWorker(ctx context.Context, workerID, taskID, body, mode string) (*QueueMessage, error) {
	// Get worker to find session key
	worker, err := s.GetWorker(ctx, workerID)
	if err != nil {
		return nil, fmt.Errorf("get worker: %w", err)
	}

	// Persist message to database
	msg, err := s.PersistQueueMessage(ctx, worker.SessionKey, workerID, taskID, body, mode)
	if err != nil {
		return nil, fmt.Errorf("persist message: %w", err)
	}

	return msg, nil
}

// StopWorker stops a worker with specified mode.
func (s *TaskStore) StopWorker(ctx context.Context, workerID, mode string) error {
	_, err := s.GetWorker(ctx, workerID)
	if err != nil {
		return fmt.Errorf("get worker: %w", err)
	}

	switch mode {
	case "interrupt_turn":
		// Interrupt current turn but keep worker alive
		return s.UpdateWorkerStatus(ctx, workerID, "idle", nil, nil)
	case "pause":
		// Pause worker (no new messages accepted)
		return s.UpdateWorkerStatus(ctx, workerID, "stopped", nil, nil)
	case "terminate":
		// Terminate worker and kill process tree
		return s.TerminateWorker(ctx, workerID)
	default:
		return fmt.Errorf("invalid stop mode: %s", mode)
	}
}

// StartWorker starts or resumes a worker.
func (s *TaskStore) StartWorker(ctx context.Context, workerID string) error {
	worker, err := s.GetWorker(ctx, workerID)
	if err != nil {
		return fmt.Errorf("get worker: %w", err)
	}

	if worker.Status == "running" {
		return nil // Already running
	}

	return s.UpdateWorkerStatus(ctx, workerID, "running", nil, nil)
}

// ReplaceWorkerForNode replaces the active worker for a node.
func (s *TaskStore) ReplaceWorkerForNode(ctx context.Context, taskID, nodeID, reason string) (*Worker, error) {
	// Get active worker
	active, err := s.GetActiveWorker(ctx, taskID, nodeID)
	if err != nil {
		return nil, fmt.Errorf("get active worker: %w", err)
	}
	if active == nil {
		return nil, fmt.Errorf("no active worker to replace")
	}

	// Terminate old worker
	err = s.TerminateWorker(ctx, active.ID)
	if err != nil {
		return nil, fmt.Errorf("terminate old worker: %w", err)
	}

	// Create new worker (caller must provide session/attempt info)
	// This is a simplified version - real impl needs attempt creation
	return nil, fmt.Errorf("replacement requires attempt creation - use ReplaceWorker instead")
}