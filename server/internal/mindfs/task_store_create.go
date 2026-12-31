package mindfs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

func (s *TaskStore) CreateTask(ctx context.Context, task Task, event TaskEvent) (Task, error) {
	return s.createTask(ctx, task, TaskWakeTarget{}, event)
}

func (s *TaskStore) createTask(ctx context.Context, task Task, target TaskWakeTarget, event TaskEvent) (Task, error) {
	created, _, _, err := s.createTaskTracked(ctx, task, target, event, nil, nil)
	return created, err
}

func (s *TaskStore) createTaskTracked(ctx context.Context, task Task, target TaskWakeTarget, event TaskEvent, intake *projectIntakeIdentity, main *ProjectContext) (Task, bool, bool, error) {
	if target.valid() {
		if err := s.ProjectWait().ensure(); err != nil {
			return Task{}, false, false, err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, false, false, err
	}
	defer tx.Rollback()
	if intake != nil {
		existing, complete, err := s.claimProjectIntake(ctx, tx, task, *intake)
		if err != nil {
			return Task{}, false, false, err
		}
		if existing != "" {
			var available bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id=? AND root_id=? AND archived_at='')`, existing, task.RootID).Scan(&available); err != nil {
				return Task{}, false, false, err
			}
			if !available {
				return Task{}, false, false, fmt.Errorf("project intake existing task unavailable")
			}
			if main != nil {
				if err := bindProjectIntakeTx(ctx, tx, *main, existing); err != nil {
					return Task{}, false, false, err
				}
			}
			if err = tx.Commit(); err != nil {
				return Task{}, false, false, err
			}
			prior, err := s.GetTask(ctx, existing)
			if err != nil || prior.RootID != task.RootID || prior.ArchivedAt != "" {
				return Task{}, false, false, fmt.Errorf("project intake existing task unavailable")
			}
			return prior, true, complete, nil
		}
	}
	if task.TaskNumber <= 0 {
		// G-ZL：编号按 root 独立取号（设备单库后同库多 root 并存，
		// (root_id, task_number) 唯一索引兜底）。
		var maxNumber int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(task_number), 0) FROM tasks WHERE root_id = ?`, task.RootID).Scan(&maxNumber); err != nil {
			return Task{}, false, false, err
		}
		task.TaskNumber = maxNumber + 1
	}
	if err := insertTask(ctx, tx, task); err != nil {
		return Task{}, false, false, err
	}
	if main != nil {
		if err := bindProjectIntakeTx(ctx, tx, *main, task.ID); err != nil {
			return Task{}, false, false, err
		}
	}
	if in, ordinary := ctx.Value(ordinaryCreateKey{}).(CreateTaskInput); ordinary && strings.TrimSpace(in.Input) != "" {
		if err := s.enqueueOrdinaryTx(ctx, tx, task, in); err != nil {
			return Task{}, false, false, err
		}
	}
	if err := insertTaskEvent(ctx, tx, event); err != nil {
		return Task{}, false, false, err
	}
	if target.valid() {
		if err := s.ProjectWait().registerTaskWake(ctx, tx, task.RootID, task.ID, target, "", task.CreatedAt); err != nil {
			return Task{}, false, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Task{}, false, false, err
	}
	return task, false, false, nil
}

var ErrProjectTaskIntakeConflict = errors.New("project intake identity conflicts with prior request")

// projectIntakeIdentity retains no user text in the durable deduplication row.
type projectIntakeIdentity struct {
	key, payload string
	messageID    string
	sequence     int
}

func projectIntakeDigest(v any) string {
	data, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
func newProjectIntakeIdentity(root string, split ProjectTaskSplit, name, body string) projectIntakeIdentity {
	identity := projectIntakeIdentity{
		key: projectIntakeDigest(struct {
			Root, Message string
			Sequence      int
		}{root, split.MessageID, split.Sequence}),
		payload: projectIntakeDigest(struct {
			Name, Goal, Body string
			Tree             bool `json:"tree,omitempty"`
		}{strings.TrimSpace(name), strings.TrimSpace(split.Goal), body, split.CreateWorktree}),
		messageID: split.MessageID, sequence: split.Sequence,
	}
	if split.Launch != "" {
		identity.payload = projectIntakeDigest([]any{identity.payload, split.Launch, split.Agent, split.Model, split.Effort})
	}
	return identity
}
func (s *TaskStore) ensureProjectIntakeSchema(ctx context.Context) error {
	s.intakeSchemaMu.Lock()
	defer s.intakeSchemaMu.Unlock()
	if s.intakeSchemaReady {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS project_task_intakes (root_id TEXT NOT NULL, identity_hash TEXT NOT NULL, payload_hash TEXT NOT NULL, task_id TEXT NOT NULL, completed INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(root_id, identity_hash))`)
	if err == nil {
		s.intakeSchemaReady = true
	}
	return err
}

// claimProjectIntake runs before task insertion in the same write transaction.
// Old creation events have no immutable original name and disappear on deletion;
// only surviving unambiguous events can be conservatively recovered.
func (s *TaskStore) claimProjectIntake(ctx context.Context, tx *sql.Tx, task Task, id projectIntakeIdentity) (string, bool, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO project_task_intakes(root_id,identity_hash,payload_hash,task_id,completed) VALUES(?,?,?,?,0) ON CONFLICT(root_id,identity_hash) DO NOTHING`, task.RootID, id.key, id.payload, task.ID)
	if err != nil {
		return "", false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", false, err
	}
	if n == 0 {
		var hash, prior string
		var completed bool
		if err = tx.QueryRowContext(ctx, `SELECT payload_hash,task_id,completed FROM project_task_intakes WHERE root_id=? AND identity_hash=?`, task.RootID, id.key).Scan(&hash, &prior, &completed); err != nil {
			return "", false, err
		}
		if hash != id.payload {
			return "", false, ErrProjectTaskIntakeConflict
		}
		return prior, completed, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.name,e.payload_json FROM task_events e JOIN tasks t ON t.id=e.task_id WHERE t.root_id=? AND e.type='task_created' AND json_valid(e.payload_json) AND json_extract(e.payload_json,'$.project_split.message_id')=? AND json_extract(e.payload_json,'$.project_split.sequence')=?`, task.RootID, id.messageID, id.sequence)
	if err != nil {
		return "", false, err
	}
	var prior, name, raw string
	count := 0
	for rows.Next() {
		if err = rows.Scan(&prior, &name, &raw); err != nil {
			rows.Close()
			return "", false, err
		}
		count++
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return "", false, err
	}
	rows.Close()
	if count > 1 {
		return "", false, errors.New("ambiguous legacy project intake")
	}
	if count == 0 {
		return "", false, nil
	}
	var original struct {
		Input string           `json:"input"`
		Split ProjectTaskSplit `json:"project_split"`
	}
	if json.Unmarshal([]byte(raw), &original) != nil || newProjectIntakeIdentity(task.RootID, original.Split, name, original.Input).payload != id.payload {
		return "", false, ErrProjectTaskIntakeConflict
	}
	if _, err = tx.ExecContext(ctx, `UPDATE project_task_intakes SET task_id=? WHERE root_id=? AND identity_hash=?`, prior, task.RootID, id.key); err != nil {
		return "", false, err
	}
	return prior, false, nil
}
