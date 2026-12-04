package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// QuestionByToolUseID 按会话 + tool_use_id 找对应的任务提问卡。回答可以从任务
// 对话或会话查看器任一侧发起，两处必须落到同一张卡上，所以这是点查而不是列表过滤。
func (s *ActivityStore) QuestionByToolUseID(ctx context.Context, sessionKey, toolUseID string) (*TaskActivity, error) {
	sessionKey = strings.TrimSpace(sessionKey)
	toolUseID = strings.TrimSpace(toolUseID)
	if sessionKey == "" || toolUseID == "" {
		return nil, ErrActivityNotFound
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT `+activitySelectColumns+` FROM task_activities
		 WHERE session_key = ? AND tool_use_id = ? AND type = ?
		 ORDER BY created_at DESC, rowid DESC LIMIT 1`,
		sessionKey, toolUseID, ActivityTypeQuestion)
	activity, err := scanActivityRecord(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrActivityNotFound
	}
	if err != nil {
		return nil, err
	}
	return activity, nil
}

// OpenQuestionsBySession 返回某会话里仍停在 waiting_user 的提问卡。回合结束
// （正常完成 / 取消 / harness 失败）时用它们做兜底收口：如果 harness 没发
// tool update，这些卡会永远挡住任务对话的输入框。
func (s *ActivityStore) OpenQuestionsBySession(ctx context.Context, sessionKey string) ([]*TaskActivity, error) {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+activitySelectColumns+` FROM task_activities
		 WHERE session_key = ? AND type = ? AND status = ?
		 ORDER BY created_at ASC, rowid ASC`,
		sessionKey, ActivityTypeQuestion, ActivityStatusWaitingUser)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []*TaskActivity{}
	for rows.Next() {
		activity, err := scanActivityRecord(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, activity)
	}
	return items, rows.Err()
}

// SetWorkflowLink records the run/version an agent reply is executing. The
// activity row is inserted before the run exists, so the link is written after
// the run is persisted instead of leaving a hidden run with no activity.
func (s *ActivityStore) SetWorkflowLink(ctx context.Context, id, runID, versionID string) error {
	id = strings.TrimSpace(id)
	runID = strings.TrimSpace(runID)
	if id == "" || runID == "" {
		return errors.New("activity id and run id required")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE task_activities SET run_id = ?, workflow_version_id = ?, updated_at = ? WHERE id = ?`,
		runID, strings.TrimSpace(versionID), time.Now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return err
	}
	return ensureActivityUpdated(res, id)
}

// ResolvePrompt 把一张 waiting_user 的 Prompt 卡收成终态（completed/cancelled/
// failed），同时写回 payload（例如答案或 gate 决定）。只有 waiting_user 行会
// 变；重复/迟到的调用返回 changed=false，后到的结果绝不覆盖先到的。
func (s *ActivityStore) ResolvePrompt(ctx context.Context, id, status, payloadJSON string, summary *string) (*TaskActivity, bool, error) {
	status = strings.TrimSpace(status)
	switch status {
	case ActivityStatusCompleted, ActivityStatusCancelled, ActivityStatusFailed:
	default:
		return nil, false, fmt.Errorf("%w: %q", ErrInvalidActivityStatus, status)
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, false, errors.New("activity id required")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var (
		res sql.Result
		err error
	)
	if summary != nil {
		res, err = s.db.ExecContext(ctx,
			`UPDATE task_activities SET status=?, summary=?, payload_json=?, updated_at=?, completed_at=? WHERE id=? AND status=?`,
			status, truncateSummary(*summary), payloadJSON, now, now, id, ActivityStatusWaitingUser)
	} else {
		res, err = s.db.ExecContext(ctx,
			`UPDATE task_activities SET status=?, payload_json=?, updated_at=?, completed_at=? WHERE id=? AND status=?`,
			status, payloadJSON, now, now, id, ActivityStatusWaitingUser)
	}
	if err != nil {
		return nil, false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	activity, err := s.Get(ctx, id)
	if err != nil {
		return nil, false, err
	}
	return activity, affected == 1, nil
}

// FillCompletedPromptPayload 给已经 completed、但还没有答案的 Prompt 卡补写
// 迟到答案。以原 payload 做 CAS：并发补写只有第一个生效，已有答案不被覆盖。
// 只对 completed 行生效，waiting_user 走 ResolvePrompt。
func (s *ActivityStore) FillCompletedPromptPayload(ctx context.Context, id, oldPayload, payloadJSON string) (*TaskActivity, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, false, errors.New("activity id required")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE task_activities SET payload_json=?, updated_at=? WHERE id=? AND status=? AND payload_json=?`,
		payloadJSON, time.Now().UTC().Format(time.RFC3339Nano), id, ActivityStatusCompleted, oldPayload)
	if err != nil {
		return nil, false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	activity, err := s.Get(ctx, id)
	if err != nil {
		return nil, false, err
	}
	return activity, affected == 1, nil
}
