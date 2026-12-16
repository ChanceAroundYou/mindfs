package kanban

import (
	"context"
	"fmt"
	"log"
	"time"
)

// MigrateExistingAttemptsToWorkers migrates existing workflow_node_runs to workflow_workers.
// This is a one-time migration for existing running/waiting_user attempts.
func (s *TaskStore) MigrateExistingAttemptsToWorkers(ctx context.Context) error {
	// Find all running/waiting_user attempts without a Worker record
	rows, err := s.db.QueryContext(ctx,
		`SELECT n.id, n.task_id, n.node_id, n.session_key, t.task_type
		 FROM workflow_node_runs n
		 JOIN tasks t ON t.id = n.task_id
		 WHERE n.status IN ('running', 'waiting_user')
		 AND NOT EXISTS (SELECT 1 FROM workflow_workers w WHERE w.attempt_id = n.id)`)
	if err != nil {
		return fmt.Errorf("query existing attempts: %w", err)
	}
	defer rows.Close()

	migrated := 0
	for rows.Next() {
		var attemptID, taskID, nodeID, sessionKey, taskType string
		if err := rows.Scan(&attemptID, &taskID, &nodeID, &sessionKey, &taskType); err != nil {
			log.Printf("[kanban] migration skip attempt %s: scan error %v", attemptID, err)
			continue
		}

		// Create Worker record (assume agent_name=claude for existing attempts)
		now := time.Now()
		workerID := generateWorkerID()

		_, err := s.db.ExecContext(ctx,
			`INSERT INTO workflow_workers (id, task_id, node_id, attempt_id, session_key, agent_name, generation, status, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, ?)`,
			workerID, taskID, nodeID, attemptID, sessionKey, "claude", "running", now, now,
		)
		if err != nil {
			log.Printf("[kanban] migration failed for attempt %s: %v", attemptID, err)
			continue
		}

		log.Printf("[kanban] migration.success attempt=%s worker=%s", attemptID, workerID)
		migrated++
	}

	log.Printf("[kanban] migration.completed migrated=%d attempts", migrated)
	return nil
}