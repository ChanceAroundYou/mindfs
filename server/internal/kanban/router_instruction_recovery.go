package kanban

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"
)

// Only user instructions without a durable decision belong to this scanner.
// Decision recovery owns the handoff after InsertDecision commits.
func (rs *RouterService) watchInstructions() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-rs.closed:
			return
		case <-ticker.C:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := rs.recoverQueuedMessages(ctx)
		cancel()
		if err != nil {
			log.Printf("[router] recover.instructions root=%s err=%v", rs.rootID, err)
		}
	}
}

func (rs *RouterService) recoverQueuedMessages(ctx context.Context) error {
	return errors.Join(rs.recoverRouterMessages(ctx), rs.recoverNodeMessages(ctx))
}

func (rs *RouterService) recoverRouterMessages(ctx context.Context) error {
	if rs.agent() == nil {
		return nil
	}
	rows, err := rs.store.db.QueryContext(ctx, `SELECT DISTINCT q.task_id FROM message_queue q JOIN tasks t ON t.id=q.task_id WHERE q.root_id=? AND q.target_kind=? AND t.archived_at='' AND t.status IN (?,?)`, rs.rootID, MessageTargetRouter, StatusPending, StatusRunning)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	svc, err := rs.service.ActivityServiceForRoot(rs.rootID)
	if err != nil {
		return err
	}
	if svc.router != rs {
		return nil
	}
	var errs []error
	for _, id := range ids {
		task, err := svc.tasks.GetTask(ctx, id)
		if err == nil {
			_, err = svc.scheduleInstructions(ctx, task, "")
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Serialise the snapshot and submission, not the model turn. A concurrent
// submitter may have committed first; it must be enqueued first as well.
func (s *ActivityService) scheduleInstructions(ctx context.Context, task Task, want string) (*TaskActivity, error) {
	rs := s.router
	if rs == nil || rs.agent() == nil {
		return nil, ErrRouterUnavailable
	}
	mode := rs.service.RouterConfig().ModeForRoot(task.RootID)
	if mode != RouterModeRoute && mode != RouterModeCoordinate {
		return nil, ErrRouterUnavailable
	}
	lane := rs.lane(task.ID)
	lane.submit.Lock()
	defer lane.submit.Unlock()
	messages, err := NewMessageQueueStore(s.activities.db).ListPendingForTarget(ctx, MessageTarget{TaskID: task.ID, Kind: MessageTargetRouter})
	if err != nil {
		return nil, err
	}
	var result *TaskActivity
	legacyPending := false
	for _, msg := range messages {
		if msg.RootID != task.RootID {
			return nil, ErrCommentConflict
		}
		if isTaskMessageKey(msg.IdempotencyKey) {
			// 新运行时：message_queue 行即真值。不建占位行、不回读
			// task_activities，载荷随 trigger 走；调用方已持 submit 锁。
			if err := s.scheduleTaskMessageLocked(ctx, task, msg); err != nil {
				return nil, err
			}
			if want != "" && msg.ID == want {
				payload, _ := decodeTaskMessagePayload(msg.PayloadJSON)
				result = messageAnchorActivity(&RouterUserMessage{
					ID: msg.ID, Body: msg.Body, WorkflowChoice: payload.WorkflowChoice,
					WorkflowVersionID: payload.WorkflowVersionID, At: msg.CreatedAt,
				}, task)
			}
			continue
		}
		legacyPending = true
		id, ok := strings.CutPrefix(msg.IdempotencyKey, "comment:")
		if !ok {
			return nil, ErrCommentConflict
		}
		user, err := s.activities.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if user.TaskID != task.ID || user.Type != ActivityTypeUserMessage || user.Body != msg.Body {
			return nil, ErrCommentConflict
		}
		placeholder, err := s.scheduleInstruction(ctx, task, user, mode)
		if err != nil {
			return placeholder, err
		}
		if id == want {
			result = placeholder
		}
	}
	if result == nil && want != "" && legacyPending {
		return s.activities.Get(ctx, "router-reply:"+want)
	}
	return result, nil
}

func (s *ActivityService) scheduleInstruction(ctx context.Context, task Task, user *TaskActivity, mode RouterMode) (*TaskActivity, error) {
	placeholder := s.newAgentActivity(task, CommentWorkflowChoiceEmpty)
	placeholder.ID = "router-reply:" + user.ID
	created, err := s.activities.InsertOrIgnore(ctx, placeholder)
	if err != nil {
		return nil, err
	}
	if created {
		s.broadcastCreated(placeholder)
	} else {
		placeholder, err = s.activities.Get(ctx, placeholder.ID)
		if err != nil {
			return nil, err
		}
		if placeholder.TaskID != task.ID || placeholder.Type != ActivityTypeAgentReply {
			return nil, ErrCommentConflict
		}
	}
	if err := s.prepareRouterTurn(ctx, task, placeholder); err != nil {
		return placeholder, err
	}
	selection := activityTurnSelection(user)
	s.router.enqueueInstruction(ctx, RouterTrigger{Kind: RouterTriggerUserMessage, TaskID: task.ID, RootID: task.RootID, UserActivityID: user.ID, PlaceholderID: placeholder.ID, TurnID: "msg:" + user.ID, Mode: mode, Agent: selection.Agent, Model: selection.Model, Effort: selection.Effort})
	return placeholder, nil
}

// Caller holds lane.mu.
func (lane *routerLane) hasInstruction(trigger RouterTrigger) bool {
	if trigger.Kind != RouterTriggerUserMessage {
		return false
	}
	if lane.activeTurn == trigger.TurnID {
		return true
	}
	for _, pending := range lane.queue {
		if pending.TurnID == trigger.TurnID {
			return true
		}
	}
	return false
}

func (rs *RouterService) flushStartupNotices() {
	if len(rs.startupNotices) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, reason := range rs.startupNotices {
		rs.finalizeRecoveredFailures(ctx, reason)
	}
	rs.startupNotices = nil
}
