package mindfs

import "context"

type projectTaskScopeSource interface {
	resolve(context.Context, *TaskStore, string, string) (*ProjectDialogActionPilot, bool, error)
	tasks(context.Context, *TaskStore, string) []string
}
type pilotKey struct{ root, task string }

func (s *Service) injectedPilot(root, task string) *ProjectDialogActionPilot {
	v, _ := s.dialogPilots.Load(root)
	p, _ := v.(*ProjectDialogActionPilot)
	if p != nil && p.injected && (task == "" || task == p.TaskID) {
		return p
	}
	return nil
}

func (s *Service) projectDialogActionPilot(root string) *ProjectDialogActionPilot {
	if s == nil {
		return nil
	}
	ids := s.pilotTasks(context.Background(), root)
	if len(ids) == 0 {
		return nil
	}
	return s.taskPilot(root, ids[0])
}

func (s *Service) pilotTasks(ctx context.Context, root string) []string {
	if p := s.injectedPilot(root, ""); p != nil {
		return []string{p.TaskID}
	}
	if s.Roots == nil {
		return nil
	}
	store, err := s.taskStore(root)
	if err != nil || ensureProjectContextSchema(ctx, store.db) != nil {
		return nil
	}
	if store.scopeSource != nil {
		return store.scopeSource.tasks(ctx, store, root)
	}
	rows, err := store.db.QueryContext(ctx, `SELECT c.task_id FROM project_task_routes c JOIN tasks t ON c.root_id=t.root_id AND c.task_id=t.id WHERE c.root_id=? AND c.phase='active' AND c.owner_side='project' AND t.archived_at='' ORDER BY c.task_id`, root)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) != nil {
			return nil
		}
		ids = append(ids, id)
	}
	if rows.Err() != nil {
		return nil
	}
	return ids
}

func (s *Service) taskPilot(rootID, taskID string) *ProjectDialogActionPilot {
	if s == nil || taskID == "" {
		return nil
	}
	if s.Roots == nil {
		return s.injectedPilot(rootID, taskID)
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return nil
	}
	key := pilotKey{rootID, taskID}
	persisted, found, err := s.resolveTaskBinding(context.Background(), store, rootID, taskID)
	if err != nil {
		return nil
	}
	if found {
		if persisted == nil {
			s.dialogPilots.Delete(key)
			return nil
		}
		for {
			v, loaded := s.dialogPilots.LoadOrStore(key, persisted)
			if !loaded {
				return persisted
			}
			current, ok := v.(*ProjectDialogActionPilot)
			if ok && *current == *persisted {
				return current
			}
			if s.dialogPilots.CompareAndSwap(key, v, persisted) {
				return persisted
			}
		}
	}
	return s.injectedPilot(rootID, taskID)
}

func (s *Service) ProjectDialogActionPilotStatuses(ctx context.Context, main ProjectContext) []ProjectDialogActionPilotStatus {
	var out []ProjectDialogActionPilotStatus
	for _, id := range s.pilotTasks(ctx, main.RootID) {
		scope := s.taskPilot(main.RootID, id)
		if scope == nil || scope.ProjectID != main.ProjectID || scope.RootInstance != main.Ref.RootInstance || scope.BindingRevision != main.Ref.Revision {
			continue
		}
		status := s.taskPilotStatus(ctx, main, id)
		if status.Piloted {
			out = append(out, status)
		}
	}
	return out
}

func (s *Service) ProjectDialogActionPilotStatus(ctx context.Context, main ProjectContext) ProjectDialogActionPilotStatus {
	first := ProjectDialogActionPilotStatus{Reason: "project task binding unavailable"}
	for _, p := range s.ProjectDialogActionPilotStatuses(ctx, main) {
		if p.Eligible {
			return p
		}
		if !first.Piloted {
			first = p
		}
	}
	return first
}
