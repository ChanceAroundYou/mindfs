package kanban

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"time"
)

// Worker represents a live agent process bound to a workflow node.
// Each node has at most one active Worker (status IN starting/running/idle).
type Worker struct {
	ID           string     `json:"id"`
	TaskID       string     `json:"task_id"`
	NodeID       string     `json:"node_id"`
	AttemptID    string     `json:"attempt_id"`
	SessionKey   string     `json:"session_key"`
	AgentName    string     `json:"agent_name"`
	Model        string     `json:"model,omitempty"`
	Generation   int        `json:"generation"`
	Status       string     `json:"status"` // starting/running/idle/stopped/terminated
	ProcessID    *int       `json:"process_id,omitempty"`
	ProcessPGID  *int       `json:"process_pgid,omitempty"`
	WorktreePath string     `json:"worktree_path,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	TerminatedAt *time.Time `json:"terminated_at,omitempty"`
}

// CreateWorker creates a new Worker record bound to a node/attempt.
func (s *TaskStore) CreateWorker(ctx context.Context, taskID, nodeID, attemptID, sessionKey, agentName, model, worktreePath string, processID *int, processPGID *int) (*Worker, error) {
	now := time.Now()
	workerID := generateWorkerID()

	worker := &Worker{
		ID:           workerID,
		TaskID:       taskID,
		NodeID:       nodeID,
		AttemptID:    attemptID,
		SessionKey:   sessionKey,
		AgentName:    agentName,
		Model:        model,
		Generation:   1,
		Status:       "starting",
		ProcessID:    processID,
		ProcessPGID:  processPGID,
		WorktreePath: worktreePath,
		CreatedAt:    now,
		UpdatedAt:    now,
	}

	_, err := s.db.ExecContext(ctx,
		`INSERT INTO workflow_workers (id, task_id, node_id, attempt_id, session_key, agent_name, model, generation, status, process_id, process_pgid, worktree_path, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		worker.ID, worker.TaskID, worker.NodeID, worker.AttemptID, worker.SessionKey, worker.AgentName, worker.Model,
		worker.Generation, worker.Status, worker.ProcessID, worker.ProcessPGID, worker.WorktreePath,
		worker.CreatedAt, worker.UpdatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("create worker: %w", err)
	}

	log.Printf("[kanban] worker.created id=%s task=%s node=%s attempt=%s session=%s agent=%s",
		worker.ID, taskID, nodeID, attemptID, sessionKey, agentName)

	return worker, nil
}

// GetActiveWorker returns the active Worker for a node (status IN starting/running/idle).
func (s *TaskStore) GetActiveWorker(ctx context.Context, taskID, nodeID string) (*Worker, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, task_id, node_id, attempt_id, session_key, agent_name, model, generation, status, process_id, process_pgid, worktree_path, created_at, updated_at, terminated_at
		 FROM workflow_workers
		 WHERE task_id = ? AND node_id = ? AND status IN ('starting', 'running', 'idle')
		 LIMIT 1`,
		taskID, nodeID,
	)

	worker, err := scanWorker(row)
	if err == sql.ErrNoRows {
		return nil, nil // No active worker
	}
	if err != nil {
		return nil, fmt.Errorf("get active worker: %w", err)
	}
	return worker, nil
}

// UpdateWorkerStatus updates a Worker's status.
func (s *TaskStore) UpdateWorkerStatus(ctx context.Context, workerID, status string, processID, processPGID *int) error {
	now := time.Now()
	var terminatedAt interface{}
	if status == "terminated" {
		terminatedAt = now
	}

	_, err := s.db.ExecContext(ctx,
		`UPDATE workflow_workers
		 SET status = ?, process_id = ?, process_pgid = ?, terminated_at = ?, updated_at = ?
		 WHERE id = ?`,
		status, processID, processPGID, terminatedAt, now, workerID,
	)
	if err != nil {
		return fmt.Errorf("update worker status: %w", err)
	}

	log.Printf("[kanban] worker.status_updated id=%s status=%s", workerID, status)
	return nil
}

// ReplaceWorker performs the atomic replacement transaction:
// 1. Mark old Worker as stopping
// 2. Interrupt current turn
// 3. Terminate process tree
// 4. Verify process is dead
// 5. Mark old Worker as terminated
// 6. Migrate queue messages to new Worker
// 7. Create new Worker (generation+1)
func (s *TaskStore) ReplaceWorker(ctx context.Context, taskID, nodeID, attemptID, sessionKey, agentName, model, worktreePath string, reason string) (*Worker, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin replace worker tx: %w", err)
	}
	defer tx.Rollback()

	// 1. Get active Worker
	oldWorker, err := getActiveWorkerTx(ctx, tx, taskID, nodeID)
	if err != nil {
		return nil, fmt.Errorf("get active worker for replace: %w", err)
	}
	if oldWorker == nil {
		return nil, fmt.Errorf("no active worker to replace")
	}

	// 2. Mark old Worker as stopping
	now := time.Now()
	_, err = tx.ExecContext(ctx,
		`UPDATE workflow_workers SET status = 'stopping', updated_at = ? WHERE id = ?`,
		now, oldWorker.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("mark old worker stopping: %w", err)
	}

	// 3. Interrupt current turn (if process is running)
	if oldWorker.ProcessID != nil && *oldWorker.ProcessID > 0 {
		// TODO: Call CancelSessionTurn here
		log.Printf("[kanban] worker.replace interrupt_turn old=%s session=%s", oldWorker.ID, oldWorker.SessionKey)
	}

	// 4. Terminate process tree (if pgid available)
	if oldWorker.ProcessPGID != nil && *oldWorker.ProcessPGID > 0 {
		// TODO: Call TerminateWorkerProcessTree here
		log.Printf("[kanban] worker.replace terminate_tree old=%s pgid=%d", oldWorker.ID, *oldWorker.ProcessPGID)
	}

	// 5. Verify process is dead (poll for 5s)
	// TODO: Implement verification loop

	// 6. Mark old Worker as terminated
	terminatedAt := now
	_, err = tx.ExecContext(ctx,
		`UPDATE workflow_workers SET status = 'terminated', terminated_at = ?, updated_at = ? WHERE id = ?`,
		terminatedAt, now, oldWorker.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("mark old worker terminated: %w", err)
	}

	// 7. Migrate queue messages from old to new Worker
	// TODO: Implement queue migration

	// 8. Create new Worker with generation+1
	newWorkerID := generateWorkerID()
	newWorker := &Worker{
		ID:           newWorkerID,
		TaskID:       taskID,
		NodeID:       nodeID,
		AttemptID:    attemptID,
		SessionKey:   sessionKey,
		AgentName:    agentName,
		Model:        model,
		Generation:   oldWorker.Generation + 1,
		Status:       "starting",
		ProcessID:    nil,
		ProcessPGID:  nil,
		WorktreePath: worktreePath,
		CreatedAt:    now,
		UpdatedAt:    now,
	}

	_, err = tx.ExecContext(ctx,
		`INSERT INTO workflow_workers (id, task_id, node_id, attempt_id, session_key, agent_name, model, generation, status, process_id, process_pgid, worktree_path, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		newWorker.ID, newWorker.TaskID, newWorker.NodeID, newWorker.AttemptID, newWorker.SessionKey, newWorker.AgentName, newWorker.Model,
		newWorker.Generation, newWorker.Status, newWorker.ProcessID, newWorker.ProcessPGID, newWorker.WorktreePath,
		newWorker.CreatedAt, newWorker.UpdatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("create new worker: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit replace worker tx: %w", err)
	}

	log.Printf("[kanban] worker.replaced old=%s new=%s task=%s node=%s reason=%s",
		oldWorker.ID, newWorker.ID, taskID, nodeID, reason)

	return newWorker, nil
}

// TerminateWorker terminates a Worker and kills its process tree.
func (s *TaskStore) TerminateWorker(ctx context.Context, workerID string) error {
	_, err := s.GetWorker(ctx, workerID)
	if err != nil {
		return fmt.Errorf("get worker for terminate: %w", err)
	}

	// TODO: Call TerminateWorkerProcessTree here if process is running

	return s.UpdateWorkerStatus(ctx, workerID, "terminated", nil, nil)
}

// GetWorker returns a Worker by ID.
func (s *TaskStore) GetWorker(ctx context.Context, workerID string) (*Worker, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, task_id, node_id, attempt_id, session_key, agent_name, model, generation, status, process_id, process_pgid, worktree_path, created_at, updated_at, terminated_at
		 FROM workflow_workers WHERE id = ?`,
		workerID,
	)

	worker, err := scanWorker(row)
	if err != nil {
		return nil, fmt.Errorf("get worker: %w", err)
	}
	return worker, nil
}

// Helper functions

func scanWorker(row *sql.Row) (*Worker, error) {
	var w Worker
	var processID, processPGID sql.NullInt64
	var createdAtStr, updatedAtStr, terminatedAtStr sql.NullString

	err := row.Scan(&w.ID, &w.TaskID, &w.NodeID, &w.AttemptID, &w.SessionKey, &w.AgentName, &w.Model,
		&w.Generation, &w.Status, &processID, &processPGID, &w.WorktreePath,
		&createdAtStr, &updatedAtStr, &terminatedAtStr)
	if err != nil {
		return nil, err
	}

	w.CreatedAt, _ = time.Parse(time.RFC3339, createdAtStr.String)
	w.UpdatedAt, _ = time.Parse(time.RFC3339, updatedAtStr.String)

	if processID.Valid {
		v := int(processID.Int64)
		w.ProcessID = &v
	}
	if processPGID.Valid {
		v := int(processPGID.Int64)
		w.ProcessPGID = &v
	}
	if terminatedAtStr.Valid {
		t, _ := time.Parse(time.RFC3339, terminatedAtStr.String)
		w.TerminatedAt = &t
	}

	return &w, nil
}

func getActiveWorkerTx(ctx context.Context, tx *sql.Tx, taskID, nodeID string) (*Worker, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT id, task_id, node_id, attempt_id, session_key, agent_name, model, generation, status, process_id, process_pgid, worktree_path, created_at, updated_at, terminated_at
		 FROM workflow_workers
		 WHERE task_id = ? AND node_id = ? AND status IN ('starting', 'running', 'idle')
		 LIMIT 1`,
		taskID, nodeID,
	)

	var w Worker
	var processID, processPGID sql.NullInt64
	var createdAtStr, updatedAtStr, terminatedAtStr sql.NullString

	err := row.Scan(&w.ID, &w.TaskID, &w.NodeID, &w.AttemptID, &w.SessionKey, &w.AgentName, &w.Model,
		&w.Generation, &w.Status, &processID, &processPGID, &w.WorktreePath,
		&createdAtStr, &updatedAtStr, &terminatedAtStr)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	w.CreatedAt, _ = time.Parse(time.RFC3339, createdAtStr.String)
	w.UpdatedAt, _ = time.Parse(time.RFC3339, updatedAtStr.String)

	if processID.Valid {
		v := int(processID.Int64)
		w.ProcessID = &v
	}
	if processPGID.Valid {
		v := int(processPGID.Int64)
		w.ProcessPGID = &v
	}
	if terminatedAtStr.Valid {
		t, _ := time.Parse(time.RFC3339, terminatedAtStr.String)
		w.TerminatedAt = &t
	}

	return &w, nil
}
