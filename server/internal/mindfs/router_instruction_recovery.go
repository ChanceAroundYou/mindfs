package mindfs

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"
)

// Recover pending Worker reports independently of user instructions.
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
		mode := rs.service.RouterConfig().ModeForRoot(rs.rootID)
		var err error
		if mode == RouterModeRoute || mode == RouterModeCoordinate {
			err = rs.recoverQueuedMessages(ctx)
		} else {
			err = rs.recoverRouterMessages(ctx)
		}
		if mode != RouterModeCoordinate {
			_, eventErr := rs.ConsumeRouterEvents(ctx, time.Now())
			err = errors.Join(err, eventErr)
		}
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
	if rs.legacyModelForTest && rs.agent() == nil {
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
	if rs == nil || (rs.legacyModelForTest && rs.agent() == nil) {
		return nil, ErrRouterUnavailable
	}
	mode := rs.service.RouterConfig().ModeForRoot(task.RootID)
	lane := rs.lane(task.ID)
	lane.submit.Lock()
	defer lane.submit.Unlock()
	messages, err := NewMessageQueueStore(s.activities.db).ListPendingForTarget(ctx, MessageTarget{TaskID: task.ID, Kind: MessageTargetRouter})
	if err != nil {
		return nil, err
	}
	// Reports are independent of user instruction admission and lane occupancy.
	remaining := messages[:0]
	for _, msg := range messages {
		if msg.RootID != task.RootID {
			return nil, ErrCommentConflict
		}
		if isTaskMessageKey(msg.IdempotencyKey) {
			payload, err := decodeTaskMessagePayload(msg.PayloadJSON)
			if err != nil {
				return nil, err
			}
			if payload.Origin != "" && payload.Origin != ProjectDialogOriginUser {
				if payload.Origin == "worker" {
					if err := rs.forwardOneProjectInstruction(ctx, s.tasks, msg); err != nil {
						logProjectInstructionHold(task.ID, err)
					}
				}
				continue
			}
		}
		remaining = append(remaining, msg)
	}
	messages = remaining
	if len(messages) == 0 && want == "" {
		return nil, nil
	}
	if !rs.legacyModelForTest && (rs.agent() == nil || (mode != RouterModeRoute && mode != RouterModeCoordinate)) && !rs.projectInstructionEligible(ctx, task) {
		return nil, ErrRouterUnavailable
	}
	if rs.legacyModelForTest && mode != RouterModeRoute && mode != RouterModeCoordinate {
		return nil, ErrRouterUnavailable
	}
	// 停机积压的消息合并判读。已进入 lane 的回合由原路径消费，避免扫描时
	// 把正在处理的留言再次附到下一轮。暂缓执行的消息继续等 RunNow。
	lane.mu.Lock()
	busy := lane.running
	lane.mu.Unlock()
	instructions := s.tasks.ProjectInstructions()
	if _, err := instructions.ReconcileJudged(ctx, task.RootID, task.ID); err != nil {
		return nil, err
	}
	var batch []string
	for _, msg := range messages {
		if busy || !isTaskMessageKey(msg.IdempotencyKey) {
			continue
		}
		if msg.RootID != task.RootID {
			return nil, ErrCommentConflict
		}
		payload, err := decodeTaskMessagePayload(msg.PayloadJSON)
		if err != nil {
			return nil, err
		}
		if payload.Deferred {
			continue
		}
		change, err := instructions.RecordChange(ctx, ProjectInstructionInput{
			RootID: task.RootID, TaskID: task.ID, MessageID: msg.ID,
			IdempotencyKey: msg.IdempotencyKey, Source: ProjectInstructionSourceUserMessage,
			Body: msg.Body, At: msg.CreatedAt,
		})
		if err != nil {
			return nil, err
		}
		if change.State != ProjectInstructionStateExplained {
			batch = append(batch, msg.ID)
		}
	}
	var result *TaskActivity
	legacyPending := false
	for _, msg := range messages {
		if msg.RootID != task.RootID {
			return nil, ErrCommentConflict
		}
		if isTaskMessageKey(msg.IdempotencyKey) {
			if len(batch) == 0 || msg.ID != batch[len(batch)-1] {
				continue
			}
			if err := s.scheduleTaskMessageLocked(ctx, task, msg, batch[:len(batch)-1]...); err != nil {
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
	if rs := s.router; rs.legacyModelForTest {
		if err := s.prepareRouterTurn(ctx, task, placeholder); err != nil {
			return placeholder, err
		}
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

// 在真正开始回合时回读，已经被取消或认领的早期留言不再进入上下文。
// 仅当决策提交时才与最新留言一起消费。
func (rs *RouterService) recoveryContext(ctx context.Context, trigger RouterTrigger) (string, error) {
	um := trigger.UserMessage
	if um == nil || len(um.recoveredIDs) == 0 {
		return "", nil
	}
	var text strings.Builder
	var included []string
	for _, id := range um.recoveredIDs {
		m, err := rs.taskStore().MessageQueue().GetMessage(ctx, id)
		if errors.Is(err, ErrMessageNotFound) {
			continue
		}
		if err != nil {
			return "", err
		}
		if m.TaskID != trigger.TaskID || m.RootID != trigger.RootID || m.TargetKind != MessageTargetRouter {
			return "", ErrCommentConflict
		}
		if len(included) == 0 {
			text.WriteString("【此前未处理的留言，按时间顺序】请与最新留言一并判读，保留独立问题，冲突时遵守最新要求，不单独执行旧指令。")
		}
		text.WriteString("\n[" + id + "] " + m.Body)
		included = append(included, id)
	}
	um.recoveredIDs = included
	if len(included) == 0 {
		return "", nil
	}
	return text.String() + "\n\n【最新留言】\n", nil
}
