package kanban

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

func (s *ActivityStore) persistUserInstruction(ctx context.Context, a *TaskActivity) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := insertActivity(ctx, tx, a, false); err != nil {
		return err
	}
	if a.ReplyToID != "" {
		var valid bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_activities WHERE task_id=? AND id=? AND status=?) AND NOT EXISTS(SELECT 1 FROM task_activities WHERE task_id=? AND reply_to_id=? AND type=? AND id<>?)`, a.TaskID, a.ReplyToID, ActivityStatusWaitingUser, a.TaskID, a.ReplyToID, ActivityTypeUserMessage, a.ID).Scan(&valid)
		if err != nil {
			return err
		}
		if !valid {
			return ErrQuestionAlreadyAnswered
		}
	}
	if err := queueActivityTx(ctx, tx, a); err != nil {
		return err
	}
	return tx.Commit()
}

func queueActivityTx(ctx context.Context, tx *sql.Tx, a *TaskActivity) error {
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id=?`, a.TaskID).Scan(&status); err != nil {
		return err
	}
	if err := routeTaskStatusError(status); err != nil {
		return err
	}
	if a.Status == ActivityStatusQueued {
		return nil
	}
	q := MessageQueueStore{exec: tx}
	_, _, err := q.Enqueue(ctx, QueuedMessage{RootID: a.RootID, TaskID: a.TaskID, TargetKind: MessageTargetRouter, Body: a.Body, IdempotencyKey: "comment:" + a.ID})
	return err
}

// ClaimFirstQueuedUserMessage 领走任务里最早一条排队留言（status=queued），
// 并把状态清空。只有 RowsAffected==1 的调用方拿到留言：两个「立即执行」同时
// 到达时不会派发两轮。没有排队留言时返回 ErrActivityNotFound。
func (s *ActivityStore) ClaimFirstQueuedUserMessage(ctx context.Context, taskID string) (*TaskActivity, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+activitySelectColumns+` FROM task_activities
		 WHERE task_id = ? AND role = ? AND status = ?
		 ORDER BY created_at ASC, rowid ASC LIMIT 1`,
		strings.TrimSpace(taskID), RoleUser, ActivityStatusQueued)
	activity, err := scanActivityRecord(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrActivityNotFound
	}
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`UPDATE task_activities SET status = '', updated_at = ? WHERE id = ? AND status = ?`,
		time.Now().UTC().Format(time.RFC3339Nano), activity.ID, ActivityStatusQueued)
	if err != nil {
		return nil, err
	}
	claimed, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if claimed == 0 {
		return nil, ErrActivityNotFound
	}
	activity.Status = ""
	if err := queueActivityTx(ctx, tx, activity); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return activity, nil
}
