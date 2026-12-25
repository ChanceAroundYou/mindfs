package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var ErrProjectDialogDispatcherActive = errors.New("project dialog: dispatcher already active")

type projectDialogLane struct{ root, project, key string }

// 唤醒信号可以合并，正文、顺序和是否可消费始终由事务提交后的收件记录决定。
func (s *Service) notifyProjectDialog(rootID, projectID, contextKey string) {
	s.mu.Lock()
	wake := s.dialogWake[projectDialogLane{rootID, projectID, contextKey}]
	s.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

// ServeProjectDialog 由服务生命周期显式启动，每个已绑定的项目上下文至多一个循环。
// 先订阅再查库，覆盖启动时已有的收件和扫描到休眠之间的新增消息。调用者负责
// 处理故障和重启，模型结果未知的 consumed 消息不重新派发。
func (rs *RouterService) ServeProjectDialog(ctx context.Context, binding ProjectContext) error {
	if rs == nil || rs.service == nil {
		return ErrRouterUnavailable
	}
	if binding.RootID != rs.rootID || binding.TaskID != "" {
		return ErrProjectInboxTargetMismatch
	}
	s := rs.service
	store, err := s.taskStore(rs.rootID)
	if err != nil {
		return err
	}
	if err := ensureProjectDialogSchema(ctx, store.db); err != nil {
		return err
	}
	if err := store.ProjectInbox().ensureSchema(); err != nil {
		return err
	}
	lane := projectDialogLane{rs.rootID, binding.ProjectID, binding.ContextKey}
	wake := make(chan struct{}, 1)
	s.mu.Lock()
	if s.dialogWake == nil {
		s.dialogWake = make(map[projectDialogLane]chan struct{})
	}
	if s.dialogWake[lane] != nil {
		s.mu.Unlock()
		return ErrProjectDialogDispatcherActive
	}
	s.dialogWake[lane] = wake
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.dialogWake, lane)
		s.mu.Unlock()
	}()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case <-rs.closed:
			return ErrRouterUnavailable
		default:
		}
		current, ok, err := s.ResolveProjectContext(ctx, rs.rootID, binding.ProjectID, binding.ContextKey)
		if err != nil {
			return err
		}
		if !ok || current != binding {
			return ErrProjectInboxTargetMismatch
		}
		msg, err := nextProjectDialogMessage(ctx, store, binding)
		if errors.Is(err, sql.ErrNoRows) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-rs.closed:
				return ErrRouterUnavailable
			case <-wake:
				continue
			}
		}
		if err != nil {
			return fmt.Errorf("project dialog: scan inbox: %w", err)
		}
		_, err = rs.runBoundDialogTurn(ctx, binding, msg, 0)
		if err != nil && !errors.Is(err, ErrProjectDialogAlreadyConsumed) {
			return fmt.Errorf("project dialog: dispatch %s: %w", msg.ID, err)
		}
	}
}

func nextProjectDialogMessage(ctx context.Context, store *TaskStore, b ProjectContext) (ProjectDialogMessage, error) {
	// 从收件索引筛出未消费的请求，避免每次空闲检查遍历整个对话。
	return scanProjectDialogMessage(store.db.QueryRowContext(ctx, projectDialogSelect+`
 WHERE id = (
  SELECT m.id FROM project_inbox_messages i
  JOIN project_dialog_messages m ON m.id=substr(i.request_id,length('dialog:')+1)
  WHERE i.root_id=? AND i.project_id=? AND i.session_key=? AND i.task_id=''
    AND i.state='received' AND i.binding_version=? AND i.request_id='dialog:' || m.id
    AND m.root_id=i.root_id AND m.project_id=i.project_id AND m.context_key=? AND m.owner_id=? AND m.origin=?
  ORDER BY m.seq LIMIT 1
 )`, b.RootID, b.ProjectID, b.SessionKey, b.Revision, b.ContextKey, b.OwnerID, ProjectDialogOriginUser))
}

// 进入串行区后再读当前绑定。排队中的旧回合无权用旧快照覆盖新绑定。
func (rs *RouterService) resolveTurnContext(ctx context.Context, in ProjectContextRunInput) (ProjectContext, error) {
	if in.dialog == nil {
		return rs.service.EnsureProjectContext(ctx, EnsureProjectContextInput{
			RootID: in.RootID, Ref: in.Ref, ContextKey: in.ContextKey, OwnerID: in.OwnerID, TaskID: in.TaskID,
		})
	}
	c, ok, err := rs.service.ResolveProjectContext(ctx, in.RootID, in.Ref.ProjectID, in.ContextKey)
	if err != nil {
		return ProjectContext{}, err
	}
	if c.TaskID != "" {
		return ProjectContext{}, ErrProjectDialogMessageMismatch
	}
	if !ok || c.Ref != in.Ref || c.OwnerID != in.OwnerID ||
		c.SessionKey != RouterSessionKeyForProjectContext(c.ProjectID, c.ContextKey) {
		return ProjectContext{}, ErrProjectInboxTargetMismatch
	}
	return c, nil
}
