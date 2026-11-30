package scheduled

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"mindfs/server/internal/fs"
)

const tasksMetaFile = "scheduled-agent-tasks.json"

type Task struct {
	ID                 string     `json:"id"`
	RootID             string     `json:"root_id"`
	Name               string     `json:"name"`
	Enabled            bool       `json:"enabled"`
	TaskCron           string     `json:"task_cron"`
	Agent              string     `json:"agent"`
	Model              string     `json:"model,omitempty"`
	Mode               string     `json:"mode,omitempty"`
	Effort             string     `json:"effort,omitempty"`
	FastService        string     `json:"fast_service,omitempty"`
	Prompt             string     `json:"prompt"`
	WorkflowID         string     `json:"workflow_id"`
	WorkflowVersionID  string     `json:"workflow_version_id,omitempty"`
	NewSessionCron     string     `json:"new_session_cron,omitempty"`
	SessionKey         string     `json:"session_key,omitempty"`
	LastRunAt          *time.Time `json:"last_run_at,omitempty"`
	LastSuccessAt      *time.Time `json:"last_success_at,omitempty"`
	LastError          string     `json:"last_error,omitempty"`
	LastSessionResetAt *time.Time `json:"last_session_reset_at,omitempty"`
	NextRunAt          *time.Time `json:"next_run_at,omitempty"`
	NextNewSessionAt   *time.Time `json:"next_new_session_at,omitempty"`
	Running            bool       `json:"running,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

type Store struct {
	root fs.RootInfo
}

func NewStore(root fs.RootInfo) *Store {
	return &Store{root: root}
}

func (s *Store) Save(tasks []Task) error {
	sort.SliceStable(tasks, func(i, j int) bool {
		return tasks[i].CreatedAt.Before(tasks[j].CreatedAt)
	})
	data, err := json.MarshalIndent(tasks, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return s.root.WriteMetaFile(tasksMetaFile, data)
}

func (s *Service) List(ctx context.Context, rootID string) ([]Task, error) {
	store, err := s.store(rootID)
	if err != nil {
		return nil, err
	}
	tasks, err := store.List()
	if err != nil {
		return nil, err
	}
	for i := range tasks {
		s.decorateTask(&tasks[i])
	}
	return tasks, nil
}
