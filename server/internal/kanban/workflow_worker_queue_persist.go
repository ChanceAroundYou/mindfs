package kanban

import (
	"context"
	"time"
)

// QueueMessage represents a message in the worker queue (StreamHub compatible).
type QueueMessage struct {
	ID        string    `json:"id"`
	SessionKey string   `json:"session_key"`
	WorkerID  string    `json:"worker_id"`
	TaskID    string    `json:"task_id"`
	Body      string    `json:"body"`
	Mode      string    `json:"mode"` // queue/steer/interrupt
	Status    string    `json:"status"`
	Timestamp time.Time `json:"timestamp"`
}

// PersistQueueMessage persists a queue message to database.
// This is called before enqueueing to StreamHub for in-memory queue.
func (s *TaskStore) PersistQueueMessage(ctx context.Context, sessionKey, workerID, taskID, body, mode string) (*QueueMessage, error) {
	msgID := generateMessageID()
	now := time.Now()

	msg := &QueueMessage{
		ID:         msgID,
		SessionKey: sessionKey,
		WorkerID:   workerID,
		TaskID:     taskID,
		Body:       body,
		Mode:       mode,
		Status:     "queued",
		Timestamp:  now,
	}

	// Persist to database
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO workflow_worker_queue (id, worker_id, task_id, body, mode, status, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		msg.ID, msg.WorkerID, msg.TaskID, msg.Body, msg.Mode, msg.Status, msg.Timestamp.Format(time.RFC3339),
	)
	if err != nil {
		return nil, err
	}

	return msg, nil
}

// GetWorkerQueueForSession returns all queued messages for a session.
func (s *TaskStore) GetWorkerQueueForSession(ctx context.Context, sessionKey string) ([]*QueueMessage, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, worker_id, task_id, body, mode, status, created_at
		 FROM workflow_worker_queue
		 WHERE worker_id IN (SELECT id FROM workflow_workers WHERE session_key = ?)
		 AND status = 'queued'
		 ORDER BY created_at`,
		sessionKey,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var messages []*QueueMessage
	for rows.Next() {
		var msg QueueMessage
		var createdAt string
		if err := rows.Scan(&msg.ID, &msg.WorkerID, &msg.TaskID, &msg.Body, &msg.Mode, &msg.Status, &createdAt); err != nil {
			continue
		}
		msg.Timestamp, _ = time.Parse(time.RFC3339, createdAt)
		messages = append(messages, &msg)
	}

	return messages, nil
}