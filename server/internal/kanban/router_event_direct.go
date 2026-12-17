package kanban

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// 旧直连回复的溯源工具。direct_stalled 事件已随直连执行器移除（Task 9），
// 但「回复行 → 原始留言」的查找仍被启动对账与回合结算使用。
// directTurnUserActivity 找这条回复对应的原始用户留言：优先显式 ReplyToID，
// 否则回溯到它之前最近的一条用户留言。事件回合靠这个 ID 才能拿到「用户到底
// 要什么」，空着会被 beginCoordinateEventTurn 直接跳过。
func (s *Service) directTurnUserActivity(ctx context.Context, activities *ActivityStore, reply *TaskActivity) string {
	if id := strings.TrimSpace(reply.ReplyToID); id != "" {
		return id
	}
	userActivity, err := activities.PrecedingUserMessage(ctx, reply.TaskID, reply.CreatedAt, reply.ID)
	if err != nil || userActivity == nil {
		return ""
	}
	return userActivity.ID
}

// PrecedingUserMessage 返回该任务在 at 之前（同一时刻则按写入顺序在前）最近的
// 一条用户留言。没有就返回 (nil, nil)。
func (s *ActivityStore) PrecedingUserMessage(ctx context.Context, taskID string, at time.Time, excludeID string) (*TaskActivity, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, errors.New("task id required")
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT `+activitySelectColumns+` FROM task_activities
		 WHERE task_id = ? AND role = ? AND id <> ? AND created_at <= ?
		 ORDER BY created_at DESC, rowid DESC LIMIT 1`,
		taskID, RoleUser, strings.TrimSpace(excludeID), at.UTC().Format(time.RFC3339Nano))
	activity, err := scanActivityRecord(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return activity, nil
}

