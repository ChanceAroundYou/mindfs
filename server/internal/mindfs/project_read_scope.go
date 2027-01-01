package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mindfs/server/internal/gitview"
)

// Give each invocation a private target. Never change a shared reader's root.
func scopeProjectRead(spec RouterToolSpec, turn *ProjectContextTurn, base *routerToolEnv) RouterToolSpec {
	return scopeReadTarget(spec, turn, base, func(scoped *routerToolEnv) RouterToolSpec {
		for _, t := range append(scoped.projectDialogReadTools(), scoped.projectFindFiles(), scoped.projectSearchCode(), scoped.projectGitInspect()) {
			if t.Name == spec.Name {
				return t
			}
		}
		return RouterToolSpec{}
	})
}
func scopeProjectMedia(env *routerToolEnv, turn *ProjectContextTurn, msg ProjectDialogMessage, name string) RouterToolSpec {
	build := func(scoped *routerToolEnv) RouterToolSpec { return scoped.projectMediaTool(turn, msg, name) }
	return scopeReadTarget(build(env), turn, env, build)
}
func projectTaskUsesRoot(t Task) bool {
	return !t.CreateWorktree && !t.WorktreeBuilt && t.WorktreePath == "" && t.WorktreeRootID == "" && t.WorktreeBranch == ""
}

func scopeReadTarget(spec RouterToolSpec, turn *ProjectContextTurn, base *routerToolEnv, build func(*routerToolEnv) RouterToolSpec) RouterToolSpec {
	props := spec.InputSchema["properties"].(map[string]any)
	props["task_id"] = map[string]any{"type": "string", "description": "仅检查某张任务卡的工作树时传完整 ID。省略时读项目根。"}
	props["worktree_id"] = map[string]any{"type": "string", "description": "来自 project_inspect(worktrees) 的活动登记，须同时传 task_id。"}
	original := spec.Handler
	spec.Handler = func(ctx context.Context, raw json.RawMessage) (string, error) {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
			return "", errors.New("INVALID_ARGUMENTS")
		}
		var task, id string
		for k, dst := range map[string]*string{"task_id": &task, "worktree_id": &id} {
			if v, ok := fields[k]; ok {
				if json.Unmarshal(v, dst) != nil || strings.TrimSpace(*dst) == "" {
					return "", errors.New("INVALID_WORKTREE_SELECTOR")
				}
				delete(fields, k)
			}
		}
		if v, ok := fields["path"]; ok {
			var rel string
			if json.Unmarshal(v, &rel) != nil {
				return "", errors.New("INVALID_PATH")
			}
			for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
				if strings.EqualFold(strings.TrimSpace(part), ".worktree") {
					return "", errors.New("WORKTREE_SELECTOR_REQUIRED")
				}
			}
		}
		if id != "" && task == "" {
			return "", errors.New("TASK_ID_REQUIRED")
		}
		if task == "" {
			return original(ctx, raw)
		}
		if !projectHintID(task) {
			return "", errors.New("INVALID_TASK_ID")
		}
		ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		resolve := func() (*routerReadTarget, error) {
			main, err := base.routerReadTargetForTurn()
			if err != nil {
				return nil, err
			}
			scope := projectDialogMainBinding(turn)
			tasks, err := turn.holder.taskStore().ListTasks(ctx, ListTasksOptions{TaskID: task, Limit: 1, projectMain: &scope})
			if err != nil || len(tasks) != 1 {
				return nil, ErrRouterReadCrossProject
			}
			t := tasks[0]
			if id == "" && t.ID == task && projectTaskUsesRoot(t) {
				return nil, errors.New("WORKTREE_NOT_BOUND: this task has no separate worktree. For project root reads omit task_id and worktree_id")
			}
			return projectWorktreeTarget(ctx, turn.holder.taskStore(), main, task, id)
		}
		scoped := routerToolEnv{projectReadTarget: resolve}
		if t := build(&scoped); t.Name == spec.Name && t.Handler != nil {
			args, err := json.Marshal(fields)
			if err != nil {
				return "", err
			}
			return t.Handler(ctx, args)
		}
		return "", errors.New("UNKNOWN_READER")
	}
	return spec
}

// WorktreeBranch stores the requested override. A generated branch lives
// on the primary registration, not on the task. Never pick a node tree or
// substitute a different directory when the task's own binding is stale.
func projectPrimaryReadBranch(task Task, entries []WorktreeEntry, id string) string {
	if task.WorktreeRootID != "" && task.WorktreeRootID != task.RootID {
		return ""
	}
	var primary *WorktreeEntry
	matchedPath := false
	for i := range entries {
		e := &entries[i]
		if e.Path != task.WorktreePath {
			continue
		}
		matchedPath = true
		if e.State != WorktreeStateActive {
			continue
		}
		if primary != nil || e.RunflowNodeID != "" || e.TaskID != task.ID ||
			e.RootID != "" && e.RootID != task.RootID || e.Branch == "" {
			return ""
		}
		primary = e
	}
	if primary != nil {
		if id != "" && id != primary.WorktreeID || task.WorktreeBranch != "" && task.WorktreeBranch != primary.Branch {
			return ""
		}
		return primary.Branch
	}
	if id != "" || matchedPath {
		return ""
	}
	// Pre-registry rows keep their explicit branch. Only an auto-created
	// primary without any registration may use the original naming rule.
	if task.WorktreeBranch != "" {
		return task.WorktreeBranch
	}
	if len(entries) == 0 && task.CreateWorktree && task.WorktreeBuilt && task.WorktreeBranchMode == "new" && task.WorktreeRootID == task.RootID {
		return taskWorktreeBranchOf(task)
	}
	return ""
}

func projectWorktreeTarget(ctx context.Context, store *TaskStore, main *routerReadTarget, taskID, id string) (*routerReadTarget, error) {
	denied := errors.New("WORKTREE_NOT_BOUND: require current task ownership and Git registration")
	if store == nil || main == nil || store.root.ID != main.auth.RootID {
		return nil, denied
	}
	tasks, err := store.ListTasks(ctx, ListTasksOptions{TaskID: taskID, Limit: 1})
	if err != nil || len(tasks) != 1 || tasks[0].ID != taskID {
		return nil, denied
	}
	task := tasks[0]
	entries, err := store.ListWorktreeEntries(ctx, taskID)
	if err != nil {
		return nil, denied
	}
	path, branch := task.WorktreePath, projectPrimaryReadBranch(task, entries, id)
	if id != "" && branch == "" {
		for _, entry := range entries {
			if entry.WorktreeID != id || entry.RunflowNodeID == "" || entry.State != WorktreeStateActive ||
				entry.TaskID != taskID || entry.RootID != "" && entry.RootID != task.RootID || entry.Path == task.WorktreePath {
				continue
			}
			var current int
			if err = store.db.QueryRowContext(ctx, `SELECT 1 FROM runflow_nodes n JOIN runflows r ON r.id=n.run_id JOIN task_execution_engines e ON e.task_id=r.task_id AND e.runflow_id=r.id WHERE r.task_id=? AND n.id=?`, taskID, entry.RunflowNodeID).Scan(&current); err != nil {
				return nil, denied
			}
			path, branch = entry.Path, entry.Branch
			break
		}
	}
	if !filepath.IsAbs(path) || branch == "" || filepath.Clean(path) == main.root || !routerReadWithinRoot(main.root, path) {
		return nil, denied
	}
	rel, err := filepath.Rel(main.root, path)
	if err != nil || routerReadSensitivePath(rel) {
		return nil, denied
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != filepath.Clean(path) {
		return nil, denied
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return nil, denied
	}
	binding, err := gitview.InspectWorktree(ctx, main.root, path)
	if err != nil || !binding.Registered || binding.BranchName() != branch {
		return nil, denied
	}
	target := *main
	target.root = real
	target.auth.TaskID = taskID
	target.auth.RootPath = real
	return &target, nil
}

func (e *routerToolEnv) projectGitInspect() RouterToolSpec {
	return RouterToolSpec{Name: "router_git_inspect", Object: RouterToolTask, Action: "git_inspect", Class: RouterToolRead, Mutability: RouterToolReadOnly,
		Description: "核对授权仓库分支、HEAD 与未提交文件状态和增删统计。传 commit 查提交文件。history=true 查最近提交，可用 before 续页。不给任意 Git 参数。",
		InputSchema: objectSchema(map[string]any{
			"commit":  map[string]any{"type": "string", "pattern": "^[0-9a-fA-F]{7,40}$"},
			"history": map[string]any{"type": "boolean"}, "before": map[string]any{"type": "string", "pattern": "^[0-9a-fA-F]{7,40}$"},
			"offset": map[string]any{"type": "integer", "minimum": 0},
		}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var a struct {
				Commit  string
				History bool
				Before  string
				Offset  int
			}
			if err := decodeRouterReadArgs(raw, &a); err != nil {
				return "", err
			}
			if a.Offset < 0 || a.History && (a.Commit != "" || a.Offset != 0) || a.Before != "" && (!a.History || !routerReadCommitPattern.MatchString(a.Before)) || a.Commit != "" && !routerReadCommitPattern.MatchString(a.Commit) {
				return "", errors.New("INVALID_GIT_SELECTOR")
			}
			t, err := e.routerReadTargetForTurn()
			if err != nil {
				return "", err
			}
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			repo, err := gitview.ResolveRepositoryForPath(ctx, t.root)
			if err != nil || !sameRouterReadPath(repo.Path, t.root) {
				return "", errors.New("GIT_ROOT_UNAVAILABLE")
			}
			b, err := gitview.InspectWorktree(ctx, t.root, t.root)
			if err != nil || !b.Registered {
				return "", errors.New("GIT_BINDING_UNAVAILABLE")
			}
			branch, _ := redactRouterReadContent(b.BranchName())
			out := map[string]any{"branch": branch, "head": b.Head, "task_id": t.auth.TaskID}
			var items []gitview.StatusItem
			switch {
			case a.History:
				h, err := gitview.ListHistory(ctx, t.root, 15, a.Before, "")
				if err != nil || !h.Available || h.CommitMissing {
					return "", errors.New("HISTORY_UNAVAILABLE")
				}
				for i := range h.Items {
					msg, _ := redactRouterReadContent(h.Items[i].Message)
					h.Items[i].Message, _ = truncateRouterReadContent(msg, 300)
				}
				out["commits"] = h.Items
				if h.HasMore && len(h.Items) > 0 {
					out["next_before"] = h.Items[len(h.Items)-1].Hash
				}
				return marshalRouterToolJSON(out)
			case a.Commit != "":
				change, err := gitview.ListCommitFiles(ctx, t.root, a.Commit)
				if err != nil {
					return "", errors.New("COMMIT_UNAVAILABLE")
				}
				out["commit"] = change.Commit
				items = change.Items
			default:
				current, err := gitview.InspectStatus(ctx, t.root)
				if err != nil || !current.Available {
					return "", errors.New("GIT_STATUS_UNAVAILABLE")
				}
				items = current.Items
			}
			end := min(a.Offset, len(items))
			start := end
			end += min(50, len(items)-end)
			visible := []gitview.StatusItem{}
			for _, item := range items[start:end] {
				if routerReadSensitivePath(item.Path) || routerReadSensitivePath(item.OldPath) || len(item.Path)+len(item.OldPath) > 512 {
					continue
				}
				if _, sensitive := redactRouterReadContent(item.Path + " " + item.OldPath); sensitive {
					continue
				}
				visible = append(visible, item)
			}
			out["files"], out["total"], out["omitted_on_page"], out["truncated"] = visible, len(items), end-start-len(visible), end < len(items)
			if end < len(items) {
				out["next_offset"] = end
			}
			return marshalRouterToolJSON(out)
		}}
}
