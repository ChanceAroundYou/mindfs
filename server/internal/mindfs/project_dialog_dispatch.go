package mindfs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"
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
	select {
	case <-rs.closed:
		return ErrRouterUnavailable
	default:
	}
	// Only retry database contention. Drain new messages first and never
	// dispatch a model turn for an already consumed request.
	var retry <-chan time.Time
	attempt := 0
	reconcile := func() {
		retry = nil
		if err := s.recoverDialogReplies(ctx, store, binding); err != nil && ctx.Err() == nil {
			log.Printf("[router] project reply recovery root=%s project=%s err=%v", binding.RootID, binding.ProjectID, err)
			if isTaskDBBusy(err) && attempt < 3 {
				attempt++
				retry = time.After(projectDialogBackoff(attempt))
			}
		}
	}
	reconcile()
	// One inbox subscription, one foreground turn, at most one concurrent
	// event. Never abandon a live model callback on supervisor replacement.
	life, cancel := context.WithCancel(ctx)
	var background chan error
	defer func() {
		cancel()
		if background != nil {
			<-background
		}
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
		msg, err := scanNextProjectDialog(ctx, store, binding, background != nil)
		if errors.Is(err, sql.ErrNoRows) {
			if background == nil {
				queued, deferredErr := rs.enqueueDeferredProjectEvent(ctx, store, binding)
				if deferredErr != nil {
					return deferredErr
				}
				if queued {
					continue
				}
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-rs.closed:
				return ErrRouterUnavailable
			case <-wake:
				continue
			case eventErr := <-background:
				background = nil
				if eventErr != nil {
					return eventErr
				}
				continue
			case <-retry:
				reconcile()
				continue
			}
		}
		if err != nil {
			return fmt.Errorf("project dialog: scan inbox: %w", err)
		}
		if msg.Origin == ProjectDialogOriginEvent {
			finished := make(chan error, 1)
			background = finished
			go func() { finished <- rs.dispatchProjectDialog(life, store, binding, msg) }()
			continue
		}
		if err := rs.dispatchProjectDialog(ctx, store, binding, msg); err != nil {
			// A failed user request must not cancel a consumed event. Only
			// continue if scanning again cannot send this request twice.
			if background != nil && ctx.Err() == nil && !errors.Is(err, ErrProjectInboxTargetMismatch) {
				receipt, readErr := store.ProjectInbox().GetReceipt(ctx, projectDialogInboxRequestID(msg.ID))
				if readErr == nil && (receipt.State == ProjectInboxConsumed || receipt.State == ProjectInboxRevoked || receipt.State == ProjectInboxProcessed) {
					reconcile() // Recover verified effects even when the background lane stays live.
					log.Printf("[router] user turn failed during event root=%s project=%s message=%s state=%s", binding.RootID, binding.ProjectID, msg.ID, receipt.State)
					continue
				}
			}
			return err
		}
	}
}

func (rs *RouterService) dispatchProjectDialog(ctx context.Context, store *TaskStore, binding ProjectContext, msg ProjectDialogMessage) error {
	out, runErr := rs.runBoundDialogTurn(ctx, binding, msg, 0)
	request, isEvent := projectTaskEventRequestID(msg)
	_, rechecking := projectDeferredSource(request)
	// A fresh input can supersede a reconciliation even when the model
	// fails before its first tool call. Preserve the original failure.
	if isEvent && out.Turn != nil && (runErr == nil || rechecking) {
		gate := store.dialogWriteGate(binding.ProjectID)
		if err := gate.acquire(ctx, rs.closed); err != nil {
			return errors.Join(runErr, err)
		}
		err := out.Turn.checkEventInput(ctx, store, "")
		gate.release()
		if err != nil && !errors.Is(err, ErrProjectContextAuthVersionStale) {
			return errors.Join(runErr, err)
		}
	}
	if runErr != nil {
		if errors.Is(runErr, errProjectProjectionChanged) {
			return nil
		}
		if errors.Is(runErr, errDialogEmptyReply) {
			log.Printf("[router] project dialog root=%s project=%s message=%s code=empty_reply", binding.RootID, binding.ProjectID, msg.ID)
			return nil
		}
		if !errors.Is(runErr, ErrProjectDialogAlreadyConsumed) && !stoppedDialogInput(ctx, store, msg) {
			return fmt.Errorf("project dialog: dispatch %s: %w", msg.ID, runErr)
		}
		return nil
	}
	if out.SkippedTaskEvent {
		return nil
	}
	if isEvent {
		if err := confirmProjectTaskEventProcessed(ctx, store, binding, msg, out); err != nil {
			return fmt.Errorf("project dialog: confirm task event %s: %w", msg.ID, err)
		}
	} else if _, isReview := projectSessionReviewEventRequestID(msg); isReview {
		if err := confirmProjectSessionReviewProcessed(ctx, store, binding, msg, out); err != nil {
			return fmt.Errorf("project dialog: confirm review event %s: %w", msg.ID, err)
		}
	}
	return nil
}

func nextProjectDialogMessage(ctx context.Context, store *TaskStore, b ProjectContext) (ProjectDialogMessage, error) {
	return scanNextProjectDialog(ctx, store, b, false)
}

func scanNextProjectDialog(ctx context.Context, store *TaskStore, b ProjectContext, usersOnly bool) (ProjectDialogMessage, error) {
	// 从收件索引筛出未消费的请求，避免每次空闲检查遍历整个对话。用户原文始终
	// 优先；任务事件与审阅回信只认与内部收据载荷、原请求号和消息正文都对得上的显式来源。
	return scanProjectDialogMessage(store.db.QueryRowContext(ctx, projectDialogSelect+`
 WHERE id = (
  SELECT m.id FROM project_inbox_messages i
  JOIN project_dialog_messages m ON m.root_id=i.root_id AND m.project_id=i.project_id
  WHERE i.root_id=? AND i.project_id=? AND i.session_key=? AND i.task_id=''
    AND i.state='received' AND i.binding_version=? AND i.request_id<>''
    AND m.root_id=? AND m.project_id=? AND m.context_key=? AND m.owner_id=?
    AND (
      (m.origin=? AND i.request_id='dialog:' || m.id)
      OR (
        m.origin=? AND m.source=? AND m.timeline=? AND i.body=m.body
        AND substr(m.client_message_id,1,?)=?
        AND i.request_id=substr(m.client_message_id,length(?)+1)
        AND substr(i.payload_json,1,?)=?
      )
      OR (
        m.origin=? AND m.source=? AND m.timeline=? AND i.body=m.body
        AND substr(m.client_message_id,1,?)=?
        AND i.request_id=substr(m.client_message_id,length(?)+1)
        AND substr(i.payload_json,1,?)=?
      )
    )
  AND (?=0 OR m.origin=?)
  ORDER BY CASE WHEN m.origin=? THEN 0 ELSE 1 END, m.seq LIMIT 1
 )`, b.RootID, b.ProjectID, b.SessionKey, b.Revision,
		b.RootID, b.ProjectID, b.ContextKey, b.OwnerID,
		ProjectDialogOriginUser,
		ProjectDialogOriginEvent, projectTaskEventSource, projectTaskEventTimeline,
		len(projectTaskEventClientPrefix), projectTaskEventClientPrefix, projectTaskEventClientPrefix,
		len(projectTaskEventPayloadPrefix), projectTaskEventPayloadPrefix,
		ProjectDialogOriginEvent, projectSessionReviewSource, projectSessionReviewTimeline,
		len(projectSessionReviewEventClientPrefix), projectSessionReviewEventClientPrefix,
		projectSessionReviewEventClientPrefix,
		len(projectSessionReviewEventPayloadPrefix), projectSessionReviewEventPayloadPrefix,
		usersOnly, ProjectDialogOriginUser, ProjectDialogOriginUser))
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
