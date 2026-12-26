package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Serializes first-workflow provisioning across project actions. Existing task
// trees and tasks which have already run are never replaced or rebuilt here.
var projectTaskWorkspaceMu sync.Mutex

func projectGraphWritesWorkspace(graph WorkflowDefinition) bool {
	for _, n := range graph.Nodes {
		if n.Kind == NodeKindAgent && WorkflowNodeWorkspaceOf(n).WritesWorkspace {
			return true
		}
		if n.Kind == NodeKindLoop {
			if inner, err := workflowLoopGraph(n); err == nil && projectGraphWritesWorkspace(inner) {
				return true
			}
		}
	}
	return false
}

func (e *projectRunflowActionExecutor) prepareProjectTaskWorkspace(ctx context.Context, taskID string, graph WorkflowDefinition) error {
	if !projectGraphWritesWorkspace(graph) {
		return nil
	}
	projectTaskWorkspaceMu.Lock()
	defer projectTaskWorkspaceMu.Unlock()
	task, err := e.store.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	if task.CreateWorktree || task.WorktreeBuilt || strings.TrimSpace(task.WorktreePath) != "" {
		return nil
	}
	events, err := e.store.ListEvents(ctx, taskID)
	if err != nil {
		return err
	}
	projectIntake := false
	for _, event := range events {
		if event.Type == "task_created" {
			var payload struct {
				ProjectIntake bool `json:"project_intake"`
			}
			if json.Unmarshal([]byte(event.Payload), &payload) == nil {
				projectIntake = payload.ProjectIntake
			}
			break
		}
	}
	if !projectIntake {
		return nil
	}
	var found bool
	if err := e.store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runflows WHERE task_id=?)`, taskID).Scan(&found); err != nil {
		return err
	}
	if found {
		return nil
	}
	root, err := e.svc.Roots.GetRoot(task.RootID)
	if err != nil {
		return err
	}
	baseline, err := CaptureProjectDeliveryBaseline(ctx, root.RootPath)
	if err != nil {
		return fmt.Errorf("project workspace: %w", err)
	}
	if !baseline.Git {
		return nil
	}
	// Persist the retain policy before creating anything, including across a
	// crash between worktree creation and binding.
	marked := false
	for _, event := range events {
		if event.Type == "project_worktree_retain" {
			marked = true
			break
		}
	}
	if !marked {
		if err := e.store.AddEvent(ctx, TaskEvent{ID: newID("event"), TaskID: taskID, Type: "project_worktree_retain", CreatedAt: time.Now().UTC()}); err != nil {
			return err
		}
	}
	task.CreateWorktree = true
	if _, err = e.svc.ensureTaskWorktree(ctx, e.store, task); err != nil {
		return fmt.Errorf("project workspace: prepare independent worktree: %w", err)
	}
	return nil
}

// projectTaskRetainWorktree is recorded before provisioning so recovery never
// merges into the primary checkout or removes this automatically created tree.
func projectTaskRetainWorktree(ctx context.Context, store *TaskStore, taskID string) (bool, error) {
	var retained bool
	err := store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_events WHERE task_id=? AND type='project_worktree_retain')`, taskID).Scan(&retained)
	return retained, err
}
