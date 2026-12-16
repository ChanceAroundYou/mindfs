package kanban

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"time"
)

// WorkerQueueMessage represents a queued message for a Worker.
type WorkerQueueMessage struct {
	ID         string     `json:"id"`
	WorkerID   string     `json:"worker_id"`
	TaskID     string     `json:"task_id"`
	Body       string     `json:"body"`
	Mode       string     `json:"mode"` // queue/steer/interrupt
	Status     string     `json:"status"` // queued/consumed/failed
	CreatedAt  time.Time  `json:"created_at"`
	ConsumedAt *time.Time `json:"consumed_at,omitempty"`
}

// EnqueueWorkerMessage queues a message for a Worker.
func (s *TaskStore) EnqueueWorkerMessage(ctx context.Context, workerID, taskID, body, mode string) (*WorkerQueueMessage, error) {
	now := time.Now()
	msgID := generateMessageID()

	msg := &WorkerQueueMessage{
		ID:        msgID,
		WorkerID:  workerID,
		TaskID:    taskID,
		Body:      body,
		Mode:      mode,
		Status:    "queued",
		CreatedAt: now,
	}

	_, err := s.db.ExecContext(ctx,
		`INSERT INTO workflow_worker_queue (id, worker_id, task_id, body, mode, status, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		msg.ID, msg.WorkerID, msg.TaskID, msg.Body, msg.Mode, msg.Status, msg.CreatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("enqueue worker message: %w", err)
	}

	return msg, nil
}

// GetWorkerQueue returns all queued messages for a Worker.
func (s *TaskStore) GetWorkerQueue(ctx context.Context, workerID string) ([]*WorkerQueueMessage, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, worker_id, task_id, body, mode, status, created_at, consumed_at
		 FROM workflow_worker_queue
		 WHERE worker_id = ? AND status = 'queued'
		 ORDER BY created_at`,
		workerID,
	)
	if err != nil {
		return nil, fmt.Errorf("get worker queue: %w", err)
	}
	defer rows.Close()

	var messages []*WorkerQueueMessage
	for rows.Next() {
		var msg WorkerQueueMessage
		var consumedAt *time.Time
		if err := rows.Scan(&msg.ID, &msg.WorkerID, &msg.TaskID, &msg.Body, &msg.Mode, &msg.Status, &msg.CreatedAt, &consumedAt); err != nil {
			return nil, fmt.Errorf("scan worker queue message: %w", err)
		}
		msg.ConsumedAt = consumedAt
		messages = append(messages, &msg)
	}

	return messages, nil
}

// MarkWorkerMessageConsumed marks a queued message as consumed.
func (s *TaskStore) MarkWorkerMessageConsumed(ctx context.Context, messageID string) error {
	now := time.Now()
	_, err := s.db.ExecContext(ctx,
		`UPDATE workflow_worker_queue SET status = 'consumed', consumed_at = ? WHERE id = ?`,
		now, messageID,
	)
	if err != nil {
		return fmt.Errorf("mark message consumed: %w", err)
	}
	return nil
}

// MigrateWorkerQueue migrates queued messages from old Worker to new Worker.
// Only 'queue' and 'interrupt' messages are migrated; 'steer' messages are not (tied to old turn).
func (s *TaskStore) MigrateWorkerQueue(ctx context.Context, oldWorkerID, newWorkerID string) error {
	// Get all queued messages for old Worker (exclude steer mode)
	rows, err := s.db.QueryContext(ctx,
		`SELECT id FROM workflow_worker_queue
		 WHERE worker_id = ? AND status = 'queued' AND mode != 'steer'`,
		oldWorkerID,
	)
	if err != nil {
		return fmt.Errorf("get messages for migration: %w", err)
	}
	defer rows.Close()

	migrated := 0
	for rows.Next() {
		var msgID string
		if err := rows.Scan(&msgID); err != nil {
			return fmt.Errorf("scan message id: %w", err)
		}

		_, err := s.db.ExecContext(ctx,
			`UPDATE workflow_worker_queue SET worker_id = ? WHERE id = ?`,
			newWorkerID, msgID,
		)
		if err != nil {
			return fmt.Errorf("migrate message %s: %w", msgID, err)
		}
		migrated++
	}

	if migrated > 0 {
		log.Printf("[kanban] worker_queue.migrated old=%s new=%s count=%d", oldWorkerID, newWorkerID, migrated)
	}

	return nil
}

// generateMessageID generates a unique message ID.
func generateMessageID() string {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		panic(fmt.Sprintf("generate message id: %v", err))
	}
	return "msg-" + hex.EncodeToString(bytes)
}