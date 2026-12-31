package mindfs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
		if strings.TrimSpace(task.WorktreePath) == "" {
			return nil
		}
		return e.checkProjectWorkspaceBindings(ctx, task, task.WorktreePath)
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
		return e.checkProjectRootWorkspace(ctx, task)
	}
	var found bool
	if err := e.store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runflows WHERE task_id=?)`, taskID).Scan(&found); err != nil {
		return err
	}
	if found {
		return e.checkProjectRootWorkspace(ctx, task)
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
		return e.checkProjectWorkspaceBindings(ctx, task, root.RootPath)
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
	prepared, err := e.svc.ensureTaskWorktree(ctx, e.store, task)
	if err != nil {
		return fmt.Errorf("project workspace: prepare independent worktree: %w", err)
	}
	return e.checkProjectWorkspaceBindings(ctx, prepared, prepared.WorktreePath)
}

// projectTaskRetainWorktree is recorded before provisioning so recovery never
// merges into the primary checkout or removes this automatically created tree.
func projectTaskRetainWorktree(ctx context.Context, store *TaskStore, taskID string) (bool, error) {
	var retained bool
	err := store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_events WHERE task_id=? AND type='project_worktree_retain')`, taskID).Scan(&retained)
	return retained, err
}

func (e *projectRunflowActionExecutor) checkProjectRootWorkspace(ctx context.Context, task Task) error {
	root, err := e.svc.Roots.GetRoot(task.RootID)
	if err != nil {
		return err
	}
	return e.checkProjectWorkspaceBindings(ctx, task, root.RootPath)
}

func projectWorkspaceCanonical(path string) (string, error) {
	abs, err := filepath.Abs(strings.TrimSpace(path))
	if err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(canonical)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", fmt.Errorf("workspace is not a directory: %s", canonical)
	}
	return filepath.Clean(canonical), nil
}

// Detect conflicting task bindings before a workflow starts. The existing
// writer gate remains authoritative for concurrent starts after this check.
func (e *projectRunflowActionExecutor) checkProjectWorkspaceBindings(ctx context.Context, task Task, path string) error {
	target, err := projectWorkspaceCanonical(path)
	if err != nil {
		return fmt.Errorf("project workspace: %w", err)
	}
	root, err := e.svc.Roots.GetRoot(task.RootID)
	if err != nil {
		return err
	}
	rows, err := e.store.db.QueryContext(ctx, `SELECT id,task_number,status,worktree_path FROM tasks WHERE id<>? AND root_id=? AND archived_at='' AND status NOT IN ('success','cancelled') AND (status='running' OR worktree_path<>'') ORDER BY task_number,id`, task.ID, task.RootID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, status, otherPath string
		var number int
		if err := rows.Scan(&id, &number, &status, &otherPath); err != nil {
			return err
		}
		if strings.TrimSpace(otherPath) == "" {
			otherPath = root.RootPath
		}
		other, err := projectWorkspaceCanonical(otherPath)
		if err != nil {
			// A missing tree cannot currently write; do not block an unrelated tree.
			// If both bindings name the same missing path, report the conflict.
			abs, absErr := filepath.Abs(otherPath)
			if absErr == nil && filepath.Clean(abs) == target {
				return fmt.Errorf("project workspace: task #%d (%s) has the same unavailable workspace", number, id)
			}
			continue
		}
		if projectWorkspaceOverlaps(target, other) && !projectWorkspaceSeparateCheckouts(ctx, target, other) {
			return fmt.Errorf("project workspace: task #%d (%s) already uses an overlapping workspace", number, id)
		}
	}
	return rows.Err()
}

// Separate Git checkouts retain their own workspace identity even when one
// linked worktree is stored beneath the other checkout's directory.
func projectWorkspaceSeparateCheckouts(ctx context.Context, a, b string) bool {
	rootA, rootB := workspaceGitRoot(ctx, a), workspaceGitRoot(ctx, b)
	return rootA != "" && rootB != "" && rootA != rootB
}

func projectWorkspaceOverlaps(a, b string) bool {
	contains := func(parent, child string) bool {
		rel, err := filepath.Rel(parent, child)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	return contains(a, b) || contains(b, a)
}

// preflightProjectTaskWorkspace performs no provisioning and runs before the
// cutover claim, so a known conflict does not create an unknown-effect claim.
func (e *projectRunflowActionExecutor) preflightProjectTaskWorkspace(ctx context.Context, taskID string, graph WorkflowDefinition) error {
	if !projectGraphWritesWorkspace(graph) {
		return nil
	}
	task, err := e.store.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(task.WorktreePath) != "" {
		return e.checkProjectWorkspaceBindings(ctx, task, task.WorktreePath)
	}
	if task.CreateWorktree || task.WorktreeBuilt {
		return nil
	}
	events, err := e.store.ListEvents(ctx, taskID)
	if err != nil {
		return err
	}
	projectIntake := false
	for _, ev := range events {
		if ev.Type == "task_created" {
			var body struct {
				ProjectIntake bool `json:"project_intake"`
			}
			if json.Unmarshal([]byte(ev.Payload), &body) == nil {
				projectIntake = body.ProjectIntake
			}
			break
		}
	}
	var hasRun bool
	if err = e.store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runflows WHERE task_id=?)`, taskID).Scan(&hasRun); err != nil {
		return err
	}
	if projectIntake && !hasRun {
		root, err := e.svc.Roots.GetRoot(task.RootID)
		if err != nil {
			return err
		}
		base, err := CaptureProjectDeliveryBaseline(ctx, root.RootPath)
		if err != nil {
			return err
		}
		if base.Git {
			return nil
		} // provision an independent tree after claiming
	}
	return e.checkProjectRootWorkspace(ctx, task)
}
