package kanban

import (
	"context"
	"encoding/json"
	"errors"
)

// Archive actions always target the decision's task, never a model-supplied ID.
func (e *routerToolEnv) archiveTaskTool(kind RouterActionKind, description string) RouterToolSpec {
	return RouterToolSpec{Name: "router_" + string(kind), Object: RouterToolTask, Action: string(kind), Class: RouterToolWrite, Description: description,
		InputSchema: objectSchema(map[string]any{}, nil),
		Handler: func(_ context.Context, raw json.RawMessage) (string, error) {
			var args map[string]any
			if len(raw) > 0 && (json.Unmarshal(raw, &args) != nil || len(args) != 0) {
				return "", errors.New("archive takes no arguments")
			}
			if e.brief == nil || e.brief.Task.ID == "" {
				return "", errors.New("missing current task")
			}
			return e.record(RouterAction{Kind: kind})
		}}
}

func (s *ActivityService) applyTaskArchive(ctx context.Context, task Task, kind RouterActionKind) error {
	if s.archiveTask == nil || s.tasks == nil || task.RootID != s.tasks.root.ID {
		return errors.New("archive service unavailable for task root")
	}
	_, err := s.archiveTask(ctx, ArchiveTaskInput{RootID: task.RootID, TaskID: task.ID, Archived: kind == RouterActionArchiveTask})
	if err == nil {
		s.notifyTaskCard(ctx, task.ID)
	}
	return err
}
