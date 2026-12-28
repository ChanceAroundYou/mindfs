package kanban

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// ResolveTask 让执行和提醒共用同一份任务归属。仅没有任何项目绑定和切换
// 记录的普通任务返回空 Binding。快照不能授权，产生副作用前仍须按代次领取。
func (c *ProjectCutoverStore) ResolveTask(ctx context.Context, rootID, taskID string) (ProjectCutoverState, error) {
	if err := c.requireStore(); err != nil {
		return ProjectCutoverState{}, err
	}
	if rootID == "" || rootID != c.store.root.ID || strings.TrimSpace(taskID) == "" {
		return ProjectCutoverState{}, ErrProjectCutoverTargetMismatch
	}
	if err := ensureProjectCutoverSchema(ctx, c.store.db); err != nil {
		return ProjectCutoverState{}, err
	}
	tx, err := c.store.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectCutoverState{}, err
	}
	defer tx.Rollback()
	var project, key string
	var count int
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(MIN(c.project_id),''),COALESCE(MIN(c.context_key),''),COUNT(c.task_id)
 FROM tasks t LEFT JOIN project_contexts c ON c.root_id=t.root_id AND c.task_id=t.id
 WHERE t.root_id=? AND t.id=? GROUP BY t.root_id,t.id`, rootID, taskID).Scan(&project, &key, &count)
	if count > 1 {
		return ProjectCutoverState{}, ErrProjectCutoverTargetMismatch
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectCutoverState{}, ErrProjectCutoverTaskNotFound
	}
	if err != nil {
		return ProjectCutoverState{}, err
	}
	if project == "" && key == "" {
		var stale bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_task_routes WHERE root_id=? AND task_id=?) OR EXISTS(SELECT 1 FROM project_route_history WHERE root_id=? AND task_id=?)
  OR EXISTS(SELECT 1 FROM project_task_cutover_claims WHERE root_id=? AND task_id=?)`, rootID, taskID, rootID, taskID, rootID, taskID).Scan(&stale)
		if err != nil {
			return ProjectCutoverState{}, err
		}
		if stale {
			return ProjectCutoverState{}, ErrProjectCutoverBindingMismatch
		}
		return cutoverState(rootID, taskID, ProjectContext{}, nil, 0), nil
	}
	binding, ok, err := lookupProjectContext(ctx, tx, rootID, project, key)
	if err != nil {
		return ProjectCutoverState{}, err
	}
	if !ok || key == ProjectMainContextKey {
		return ProjectCutoverState{}, ErrProjectCutoverTargetMismatch
	}
	if _, _, _, err = c.normalizeTarget(rootID, taskID, binding); err != nil {
		return ProjectCutoverState{}, err
	}
	return resolveBoundRouteTx(ctx, tx, rootID, taskID, binding, c.store.scopeSource != nil)
}

// ResolveMain 从任务工作上下文定位同一绑定代次的项目主对话。接收方还须
// 在持久化事件的事务内核对目标，不在缺少绑定时创建会话或替换负责人。
func (c *ProjectCutoverStore) ResolveMain(ctx context.Context, task ProjectContext) (ProjectContext, error) {
	if err := c.requireStore(); err != nil {
		return ProjectContext{}, err
	}
	root, id, binding, err := c.normalizeTarget(task.RootID, task.TaskID, task)
	if err != nil {
		return ProjectContext{}, err
	}
	if err := ensureProjectCutoverSchema(ctx, c.store.db); err != nil {
		return ProjectContext{}, err
	}
	tx, err := c.store.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectContext{}, err
	}
	defer tx.Rollback()
	if _, err = verifyCutoverTaskBindingTx(ctx, tx, root, id, binding); err != nil {
		return ProjectContext{}, err
	}
	main, ok, err := lookupProjectContext(ctx, tx, root, binding.ProjectID, ProjectMainContextKey)
	if err != nil {
		return ProjectContext{}, err
	}
	if !ok || !authoritativeMainContext(main, root) || main.Ref != binding.Ref || main.OwnerID != binding.OwnerID {
		return ProjectContext{}, ErrProjectCutoverTargetMismatch
	}
	return main, nil
}
