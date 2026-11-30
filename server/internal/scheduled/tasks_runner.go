package scheduled

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

func (s *Service) store(rootID string) (*Store, error) {
	if s == nil || s.registry == nil {
		return nil, errors.New("scheduled service not configured")
	}
	root, err := s.registry.GetRoot(strings.TrimSpace(rootID))
	if err != nil {
		return nil, err
	}
	return NewStore(root), nil
}

func (s *Service) validateInput(in SaveInput) error {
	if err := s.validateCommonInput(in); err != nil {
		return err
	}
	if strings.TrimSpace(in.WorkflowID) == "" {
		return errors.New("workflow_id required; scheduled tasks must use a saved workflow")
	}
	if strings.TrimSpace(in.WorkflowVersionID) == "" {
		return errors.New("workflow_version_id required; scheduled tasks must pin a published workflow version")
	}
	return nil
}

// Legacy tasks were persisted before workflow bindings were required. They stay
// editable (including disable) without a binding, but cannot be re-enabled or run.
func (s *Service) validateCommonInput(in SaveInput) error {
	if strings.TrimSpace(in.RootID) == "" {
		return errors.New("root id required")
	}
	if strings.TrimSpace(in.Name) == "" {
		return errors.New("task name required")
	}
	if strings.TrimSpace(in.TaskCron) == "" {
		return errors.New("task crontab required")
	}
	if _, err := s.parser.Parse(strings.TrimSpace(in.TaskCron)); err != nil {
		return fmt.Errorf("invalid task crontab: %w", err)
	}
	if strings.TrimSpace(in.NewSessionCron) != "" {
		if _, err := s.parser.Parse(strings.TrimSpace(in.NewSessionCron)); err != nil {
			return fmt.Errorf("invalid new session crontab: %w", err)
		}
	}
	return nil
}

func noWorkflowBinding(in SaveInput) bool {
	return strings.TrimSpace(in.WorkflowID) == "" && strings.TrimSpace(in.WorkflowVersionID) == ""
}

func (s *Service) findTask(rootID, id string) (Task, error) {
	store, err := s.store(rootID)
	if err != nil {
		return Task{}, err
	}
	tasks, err := store.List()
	if err != nil {
		return Task{}, err
	}
	id = strings.TrimSpace(id)
	for _, task := range tasks {
		if task.ID == id {
			return task, nil
		}
	}
	return Task{}, errors.New("task not found")
}

func (s *Service) runTask(ctx context.Context, task Task, force bool) error {
	runKey := task.RootID + ":" + task.ID
	s.mu.Lock()
	if s.running[runKey] {
		s.mu.Unlock()
		_ = s.updateTask(task.RootID, task.ID, func(t *Task) {
			now := time.Now().UTC()
			t.LastRunAt = &now
			t.LastError = "previous run still active"
			t.UpdatedAt = now
		})
		return errors.New("previous run still active")
	}
	s.running[runKey] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.running, runKey)
		s.mu.Unlock()
	}()

	current, err := s.findTask(task.RootID, task.ID)
	if err != nil {
		return err
	}
	if !force && !current.Enabled {
		return nil
	}
	if strings.TrimSpace(current.WorkflowID) == "" {
		err := errors.New("legacy scheduled task requires a saved workflow")
		_ = s.recordRunError(current, err)
		return err
	}
	if strings.TrimSpace(current.WorkflowVersionID) == "" {
		err := errors.New("workflow_version_id required; scheduled tasks must pin a published version")
		_ = s.recordRunError(current, err)
		return err
	}
	if s.workflowRunner == nil {
		err := errors.New("saved workflow runner not configured")
		_ = s.recordRunError(current, err)
		return err
	}
	if err := s.workflowRunner.RunSavedWorkflow(ctx, current.RootID, current.WorkflowID, current.WorkflowVersionID); err != nil {
		_ = s.recordRunError(current, err)
		return err
	}
	// RunSavedWorkflow 返回 nil 只表示异步 Workflow driver 已接受本次派发，
	// 节点结果与整条 Workflow 的完成状态要由 Run/Step 轨迹承担。
	_ = s.recordRunAccepted(current)
	return nil
}

func (s *Service) recordRunError(task Task, err error) error {
	now := time.Now().UTC()
	return s.updateTask(task.RootID, task.ID, func(t *Task) {
		t.LastRunAt = &now
		t.LastError = err.Error()
		t.UpdatedAt = now
	})
}

func (s *Service) recordRunAccepted(task Task) error {
	now := time.Now().UTC()
	return s.updateTask(task.RootID, task.ID, func(t *Task) {
		t.LastRunAt = &now
		// 没有 Workflow 完成回调，这里不能写 LastSuccessAt：异步节点稍后失败
		// 时调度列表仍显示成功会让 Run/Step 轨迹与状态互相矛盾。
		t.LastError = ""
		t.UpdatedAt = now
	})
}

func (s *Service) updateTask(rootID, id string, update func(*Task)) error {
	store, err := s.store(rootID)
	if err != nil {
		return err
	}
	tasks, err := store.List()
	if err != nil {
		return err
	}
	for i := range tasks {
		if tasks[i].ID != id {
			continue
		}
		update(&tasks[i])
		return store.Save(tasks)
	}
	return errors.New("task not found")
}

func (s *Service) decorateTask(task *Task) {
	if task == nil {
		return
	}
	if schedule, err := s.parser.Parse(strings.TrimSpace(task.TaskCron)); err == nil {
		next := schedule.Next(time.Now())
		task.NextRunAt = &next
	}
	if strings.TrimSpace(task.NewSessionCron) != "" {
		if schedule, err := s.parser.Parse(strings.TrimSpace(task.NewSessionCron)); err == nil {
			base := time.Now()
			if task.LastSessionResetAt != nil && !task.LastSessionResetAt.IsZero() {
				base = task.LastSessionResetAt.UTC()
			}
			next := schedule.Next(base)
			task.NextNewSessionAt = &next
		}
	}
	s.mu.Lock()
	task.Running = s.running[task.RootID+":"+task.ID]
	s.mu.Unlock()
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
