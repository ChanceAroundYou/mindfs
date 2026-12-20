package kanban

import (
	"context"
	"fmt"
	"time"
)

// NodePark represents a waiting_user state that should be persisted for recovery.
type NodePark struct {
	RunflowNodeID string     `json:"node_run_id"`
	TaskID        string     `json:"task_id"`
	Question      string     `json:"question"`
	Answered      bool       `json:"answered"`
	Answer        string     `json:"answer,omitempty"`
	ParkedAt      time.Time  `json:"parked_at"`
	AnsweredAt    *time.Time `json:"answered_at,omitempty"`
}

// CreateNodePark creates a park record for a waiting_user node.
func (s *TaskStore) CreateNodePark(ctx context.Context, runflowNodeID, taskID, question string) (*NodePark, error) {
	now := time.Now()

	park := &NodePark{
		RunflowNodeID: runflowNodeID,
		TaskID:        taskID,
		Question:      question,
		Answered:      false,
		ParkedAt:      now,
	}

	_, err := s.db.ExecContext(ctx,
		`INSERT INTO workflow_node_parks (node_run_id, task_id, question, answered, parked_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(node_run_id) DO UPDATE SET question = ?, parked_at = ?`,
		park.RunflowNodeID, park.TaskID, park.Question, park.Answered, park.ParkedAt,
		park.Question, park.ParkedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("create node park: %w", err)
	}

	return park, nil
}

// GetNodePark returns the park record for a node run.
func (s *TaskStore) GetNodePark(ctx context.Context, runflowNodeID string) (*NodePark, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT node_run_id, task_id, question, answered, answer, parked_at, answered_at
		 FROM workflow_node_parks WHERE node_run_id = ?`,
		runflowNodeID,
	)

	var park NodePark
	var parkedAtStr, answeredAtStr *string
	var answer *string

	err := row.Scan(&park.RunflowNodeID, &park.TaskID, &park.Question, &park.Answered, &answer, &parkedAtStr, &answeredAtStr)
	if err != nil {
		return nil, fmt.Errorf("get node park: %w", err)
	}

	park.ParkedAt, _ = time.Parse(time.RFC3339, *parkedAtStr)

	if answer != nil {
		park.Answer = *answer
	}
	if answeredAtStr != nil && *answeredAtStr != "" {
		t, _ := time.Parse(time.RFC3339, *answeredAtStr)
		park.AnsweredAt = &t
	}

	return &park, nil
}

// MarkNodeParkAnswered marks a park as answered.
func (s *TaskStore) MarkNodeParkAnswered(ctx context.Context, runflowNodeID, answer string) error {
	now := time.Now()

	_, err := s.db.ExecContext(ctx,
		`UPDATE workflow_node_parks
		 SET answered = TRUE, answer = ?, answered_at = ?
		 WHERE node_run_id = ?`,
		answer, now, runflowNodeID,
	)
	if err != nil {
		return fmt.Errorf("mark park answered: %w", err)
	}

	return nil
}

// ListUnansweredParks returns all unanswered parks for a task.
func (s *TaskStore) ListUnansweredParks(ctx context.Context, taskID string) ([]*NodePark, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT node_run_id, task_id, question, answered, answer, parked_at, answered_at
		 FROM workflow_node_parks
		 WHERE task_id = ? AND answered = FALSE
		 ORDER BY parked_at`,
		taskID,
	)
	if err != nil {
		return nil, fmt.Errorf("list unanswered parks: %w", err)
	}
	defer rows.Close()

	var parks []*NodePark
	for rows.Next() {
		var park NodePark
		var parkedAtStr, answeredAtStr *string
		var answer *string

		if err := rows.Scan(&park.RunflowNodeID, &park.TaskID, &park.Question, &park.Answered, &answer, &parkedAtStr, &answeredAtStr); err != nil {
			return nil, fmt.Errorf("scan park: %w", err)
		}

		park.ParkedAt, _ = time.Parse(time.RFC3339, *parkedAtStr)

		if answer != nil {
			park.Answer = *answer
		}
		if answeredAtStr != nil && *answeredAtStr != "" {
			t, _ := time.Parse(time.RFC3339, *answeredAtStr)
			park.AnsweredAt = &t
		}

		parks = append(parks, &park)
	}

	return parks, nil
}

// MigrateExistingWaitingNodesToParks migrates existing waiting_user nodes to park records.
func (s *TaskStore) MigrateExistingWaitingNodesToParks(ctx context.Context) error {
	// Find all waiting_user nodes without a park record
	rows, err := s.db.QueryContext(ctx,
		`SELECT n.id, n.task_id, n.output_json
		 FROM workflow_node_runs n
		 WHERE n.status = 'waiting_user'
		 AND NOT EXISTS (SELECT 1 FROM workflow_node_parks p WHERE p.node_run_id = n.id)`)
	if err != nil {
		return fmt.Errorf("query waiting nodes: %w", err)
	}
	defer rows.Close()

	migrated := 0
	for rows.Next() {
		var runflowNodeID, taskID, outputJSON string
		if err := rows.Scan(&runflowNodeID, &taskID, &outputJSON); err != nil {
			continue
		}

		// Extract question from output_json (simplified - real impl should parse JSON)
		question := "节点等待用户答复"

		now := time.Now()
		_, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO workflow_node_parks (node_run_id, task_id, question, answered, parked_at)
			 VALUES (?, ?, ?, FALSE, ?)`,
			runflowNodeID, taskID, question, now,
		)
		if err == nil {
			migrated++
		}
	}

	return nil
}
