package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// writePostComment atomically records the durable instruction and its Router
// queue entry. Terminal tasks are rejected inside the transaction so a
// concurrent completion cannot race a late comment into the queue.
func (s *TaskStore) writePostComment(ctx context.Context, in PostCommentInput) (TaskActivity, QueuedMessage, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TaskActivity{}, QueuedMessage{}, false, err
	}
	defer tx.Rollback()

	var status string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id = ?`, in.TaskID).Scan(&status); err != nil {
		return TaskActivity{}, QueuedMessage{}, false, err
	}
	if err := routeTaskStatusError(status); err != nil {
		return TaskActivity{}, QueuedMessage{}, false, err
	}

	activityType := in.Type
	if activityType == "" || activityType == ActivityTypeUserComment {
		activityType = ActivityTypeUserMessage
	}
	now := s.now().UTC()
	var act TaskActivity
	existing, err := scanActivityRecord(tx.QueryRowContext(ctx,
		`SELECT `+activitySelectColumns+` FROM task_activities WHERE task_id = ? AND id = ?`,
		in.TaskID, in.CommentID))
	created := false
	switch {
	case err == nil:
		if existing.Author != in.Author || existing.Body != in.Body {
			return TaskActivity{}, QueuedMessage{}, false, ErrCommentConflict
		}
		act = *existing
	case errors.Is(err, sql.ErrNoRows):
		act = TaskActivity{
			ID: in.CommentID, TaskID: in.TaskID, RootID: s.root.ID,
			Type: activityType, Author: in.Author, Role: in.Role, Body: in.Body,
			WorkflowChoice: in.WorkflowChoice, WorkflowVersionID: in.WorkflowVersionID,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := insertPostCommentActivityTx(ctx, tx, &act); err != nil {
			return TaskActivity{}, QueuedMessage{}, false, err
		}
		created = true
	default:
		return TaskActivity{}, QueuedMessage{}, false, err
	}

	var queued QueuedMessage
	turnID := "msg:" + in.CommentID
	var decisionID string
	err = tx.QueryRowContext(ctx, `SELECT id FROM router_decisions WHERE task_id = ? AND turn_id = ? LIMIT 1`,
		in.TaskID, turnID).Scan(&decisionID)
	switch {
	case err == nil:
		// Already accepted by Router; replay must not re-enqueue the same instruction.
	case errors.Is(err, sql.ErrNoRows):
		queued, _, err = s.MessageQueueTx(tx).Enqueue(ctx, QueuedMessage{
			RootID: s.root.ID, TaskID: in.TaskID, TargetKind: MessageTargetRouter,
			Body: in.Body, IdempotencyKey: "comment:" + in.CommentID,
		})
		if err != nil {
			if errors.Is(err, ErrQueuedMessageConflict) {
				return TaskActivity{}, QueuedMessage{}, false, fmt.Errorf("%w: %v", ErrCommentConflict, err)
			}
			return TaskActivity{}, QueuedMessage{}, false, err
		}
	default:
		return TaskActivity{}, QueuedMessage{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return TaskActivity{}, QueuedMessage{}, false, err
	}
	return act, queued, created, nil
}

func insertPostCommentActivityTx(ctx context.Context, tx *sql.Tx, a *TaskActivity) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO task_activities (id, task_id, root_id, type, author, role, body, workflow_choice, workflow_version_id, status, summary, severity, class, run_id, node_run_id, session_key, payload_json, tool_use_id, reply_to_id, router_decision_id, purpose, ordinal, hidden, created_at, updated_at, completed_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.TaskID, a.RootID, a.Type, a.Author, a.Role,
		a.Body, a.WorkflowChoice, a.WorkflowVersionID, a.Status,
		truncateSummary(a.Summary), a.Severity, a.Class, a.RunID, a.NodeRunID, a.SessionKey,
		a.PayloadJSON, a.ToolUseID,
		a.ReplyToID, a.RouterDecisionID, a.Purpose, a.Ordinal, boolToInt(a.Hidden),
		a.CreatedAt.Format(time.RFC3339Nano), a.UpdatedAt.Format(time.RFC3339Nano),
		formatActivityTime(a.CompletedAt))
	return err
}

func (s *Service) deliverPostCommentToRouter(
	ctx context.Context,
	store *TaskStore,
	actSvc *ActivityService,
	task Task,
	act TaskActivity,
	queued QueuedMessage,
) (TaskActivity, ContinueRequest, error) {
	turnID := "msg:" + act.ID
	decision, err := NewRouterStore(store.db).DecisionByTurn(ctx, task.ID, turnID)
	if err != nil && !errors.Is(err, ErrRouterDecisionNotFound) {
		return act, ContinueRequest{}, err
	}
	if err == nil && decision != nil {
		// Replay of an already accepted instruction: no second Router turn or placeholder.
		if err := confirmPostCommentQueued(ctx, store, task.ID, act.ID, queued.ID); err != nil {
			return act, ContinueRequest{}, err
		}
		return act, ContinueRequest{}, nil
	}

	rs, mode, ok := s.availablePostCommentRouter(store.root.ID)
	if !ok {
		// Activity and queue row remain durable; never fall back to direct node/worker delivery.
		return act, ContinueRequest{}, fmt.Errorf("%w (root=%s mode=%s)", ErrRouterUnavailable, store.root.ID, mode)
	}

	placeholder := actSvc.newAgentActivity(task, CommentWorkflowChoiceEmpty)
	if err := actSvc.activities.Insert(ctx, placeholder); err != nil {
		return act, ContinueRequest{}, err
	}
	actSvc.broadcastCreated(placeholder)
	if err := actSvc.prepareRouterTurn(ctx, task, placeholder); err != nil {
		return act, ContinueRequest{}, err
	}
	selection := activityTurnSelection(&act)
	rs.Enqueue(RouterTrigger{
		Kind: RouterTriggerUserMessage, TaskID: task.ID, RootID: store.root.ID,
		UserActivityID: act.ID, PlaceholderID: placeholder.ID, TurnID: turnID, Mode: mode,
		Agent: selection.Agent, Model: selection.Model, Effort: selection.Effort,
	})
	return act, ContinueRequest{}, nil
}

func confirmPostCommentQueued(ctx context.Context, store *TaskStore, taskID, commentID, queuedID string) error {
	queue := store.MessageQueue()
	target := MessageTarget{TaskID: taskID, Kind: MessageTargetRouter}
	if queuedID != "" {
		_, err := queue.ConfirmConsumed(ctx, queuedID, target)
		return err
	}
	pending, err := queue.ListPending(ctx, taskID)
	if err != nil {
		return err
	}
	key := "comment:" + commentID
	for _, msg := range pending {
		if msg.TargetKind != MessageTargetRouter || msg.IdempotencyKey != key {
			continue
		}
		if _, err := queue.ConfirmConsumed(ctx, msg.ID, target); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) availablePostCommentRouter(rootID string) (*RouterService, RouterMode, bool) {
	mode := s.RouterConfig().ModeForRoot(rootID)
	if mode != RouterModeRoute && mode != RouterModeCoordinate {
		return nil, mode, false
	}
	rs := s.RouterServiceForRoot(rootID)
	if rs == nil || rs.store == nil || rs.agent() == nil {
		return nil, mode, false
	}
	return rs, mode, true
}
