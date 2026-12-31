package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// writePostComment atomically records the durable instruction and its Router
// queue entry. Terminal tasks are rejected inside the transaction so a
// concurrent completion cannot race a late comment into the queue.
//
// 用户留言真值是 message_queue 的一行（taskmsg:<commentID>），不落
// task_activities 活动行；活动形状只作为返回值留给既有服务调用方。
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
	act := TaskActivity{
		ID: in.CommentID, TaskID: in.TaskID, RootID: s.root.ID,
		Type: activityType, Author: in.Author, Role: in.Role, Body: in.Body,
		WorkflowChoice: in.WorkflowChoice, WorkflowVersionID: in.WorkflowVersionID,
		CreatedAt: now, UpdatedAt: now,
	}
	payloadJSON, err := json.Marshal(taskMessagePayload{
		WorkflowChoice:    in.WorkflowChoice,
		WorkflowVersionID: in.WorkflowVersionID,
	})
	if err != nil {
		return TaskActivity{}, QueuedMessage{}, false, fmt.Errorf("marshal task message payload: %w", err)
	}

	var queued QueuedMessage
	turnID := "msg:" + in.CommentID
	var decisionID, briefRaw string
	created := false
	err = tx.QueryRowContext(ctx, `SELECT id, brief_json FROM router_decisions WHERE task_id = ? AND turn_id = ? LIMIT 1`,
		in.TaskID, turnID).Scan(&decisionID, &briefRaw)
	switch {
	case err == nil:
		// Already accepted by Router; replay must not re-enqueue the same instruction.
		var brief routerBriefWithTrigger
		if json.Unmarshal([]byte(briefRaw), &brief) == nil && brief.Trigger.UserMessage != nil &&
			len(in.Body) <= routerBriefTriggerBodyLimit &&
			brief.Trigger.UserMessage.Body != truncateRouterText(in.Body, routerBriefTriggerBodyLimit) {
			return TaskActivity{}, QueuedMessage{}, false, ErrCommentConflict
		}
	case errors.Is(err, sql.ErrNoRows):
		// A project receipt outlives its queue row. Check it in the enqueue
		// transaction so a retry cannot resurrect a settled instruction.
		replayed, err := settledProjectComment(ctx, tx, s.root.ID, in)
		if err != nil {
			return TaskActivity{}, QueuedMessage{}, false, err
		}
		if replayed {
			return act, QueuedMessage{}, false, nil
		}
		var enqueued bool
		queued, enqueued, err = s.MessageQueueTx(tx).Enqueue(ctx, QueuedMessage{
			ID: in.CommentID, RootID: s.root.ID, TaskID: in.TaskID, TargetKind: MessageTargetRouter,
			Body: in.Body, PayloadJSON: string(payloadJSON),
			IdempotencyKey: taskMessageKeyPrefixFresh + in.CommentID,
		})
		if err != nil {
			if errors.Is(err, ErrQueuedMessageConflict) {
				return TaskActivity{}, QueuedMessage{}, false, fmt.Errorf("%w: %v", ErrCommentConflict, err)
			}
			return TaskActivity{}, QueuedMessage{}, false, err
		}
		created = enqueued
	default:
		return TaskActivity{}, QueuedMessage{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return TaskActivity{}, QueuedMessage{}, false, err
	}
	return act, queued, created, nil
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

	if queued.ID == "" {
		// Settled by the project instead of a legacy router decision.
		return act, ContinueRequest{}, nil
	}
	_, err = actSvc.scheduleInstructions(ctx, task, act.ID)
	return act, ContinueRequest{}, err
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
	key := taskMessageKeyPrefixFresh + commentID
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
