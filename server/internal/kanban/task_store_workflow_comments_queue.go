package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

func parseDBTime(s string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return time.Time{}
}
func scanContinueRequest(row interface{ Scan(...any) error }) (ContinueRequest, error) {
	var r ContinueRequest
	var created, updated string
	if err := row.Scan(&r.RequestID, &r.TaskID, &r.CommentID, &r.Status, &r.RunflowNodeID, &r.SessionKey, &created, &updated); err != nil {
		return ContinueRequest{}, err
	}
	r.CreatedAt = parseDBTime(created)
	r.UpdatedAt = parseDBTime(updated)
	return r, nil
}

// ListOpenWorkflowComments returns undelivered comments in FIFO order. Bound
// rows carry the exact node/session they must go to; pending_phase rows are
// visible but never delivered by convergence.
func (s *TaskStore) ListOpenWorkflowComments(ctx context.Context, taskID string) ([]workflowCommentRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT cr.request_id, cr.comment_id, cr.status, cr.node_run_id, cr.session_key,
		        COALESCE((SELECT a.body FROM task_activities a WHERE a.task_id=cr.task_id AND a.id=cr.comment_id), ''),
		        cr.created_at, COALESCE(q.id, '')
		 FROM continue_requests cr
		 LEFT JOIN message_queue q ON q.task_id=cr.task_id AND q.target_kind=?
		   AND q.idempotency_key='node:'||cr.comment_id
		 WHERE cr.task_id=? AND cr.status IN (?,?)
		 ORDER BY q.seq ASC, cr.created_at ASC, cr.request_id ASC`,
		MessageTargetNode, strings.TrimSpace(taskID), ContinueRequestQueued, ContinueRequestPendingPhase)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []workflowCommentRow
	for rows.Next() {
		var r workflowCommentRow
		var created string
		if err := rows.Scan(&r.RequestID, &r.CommentID, &r.Status, &r.RunflowNodeID, &r.SessionKey, &r.Body, &created, &r.DeliveryID); err != nil {
			return nil, err
		}
		r.CreatedAt = parseDBTime(created)
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetWorkflowCommentStatus updates both the canonical ContinueRequest and its
// outbox projection. Optionally (re)binds node/session in the same statement.
func (s *TaskStore) SetWorkflowCommentStatus(ctx context.Context, taskID, commentID, status, runflowNodeID, sessionKey string) error {
	taskID = strings.TrimSpace(taskID)
	commentID = strings.TrimSpace(commentID)
	now := s.now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`UPDATE continue_requests SET status=?, node_run_id=?, session_key=?, updated_at=? WHERE task_id=? AND comment_id=?`,
		status, runflowNodeID, sessionKey, now, taskID, commentID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO outbox_items(id,task_id,request_id,node_run_id,session_key,message,status,created_at,updated_at)
		 VALUES(?,?,?,?,?,COALESCE((SELECT message FROM continue_requests WHERE task_id=? AND comment_id=?),''),?,?,?)
		 ON CONFLICT(id) DO UPDATE SET node_run_id=excluded.node_run_id,session_key=excluded.session_key,message=excluded.message,status=excluded.status,updated_at=excluded.updated_at`,
		"ob-"+commentID, taskID, commentID, runflowNodeID, sessionKey, taskID, commentID, status, now, now); err != nil {
		return err
	}
	if runflowNodeID != "" {
		if _, err := tx.ExecContext(ctx,
			`UPDATE task_activities SET node_run_id=? WHERE task_id=? AND id=?`, runflowNodeID, taskID, commentID); err != nil {
			return err
		}
	}
	if status == ContinueRequestConsumed {
		if _, err := tx.ExecContext(ctx, `DELETE FROM message_queue WHERE task_id=? AND target_kind=? AND idempotency_key=? AND target_session_key=?`, taskID, MessageTargetNode, "node:"+commentID, sessionKey); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// BlockWorkflowCommentQueue marks every undelivered comment blocked. It never
// deletes rows: the activity stream keeps the user's message and the status
// says the system did not deliver it.
func (s *TaskStore) BlockWorkflowCommentQueue(ctx context.Context, taskID string) error {
	rows, err := s.ListOpenWorkflowComments(ctx, taskID)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if err := s.SetWorkflowCommentStatus(ctx, taskID, r.CommentID, ContinueRequestBlocked, r.RunflowNodeID, r.SessionKey); err != nil {
			return fmt.Errorf("block comment %s: %w", r.CommentID, err)
		}
	}
	return nil
}

// ErrCommentNotWithdrawable：这条留言已经不在「还没投递」的状态里，撤不了。
var ErrCommentNotWithdrawable = errors.New("comment is not withdrawable")

// WithdrawWorkflowComment 把一条还没投递的留言从队列里摘掉。
//
// 只有 queued / pending_phase 能撤：这两种状态意味着正文还没进过任何会话。已经
// consumed / delivery_failed / needs_user 的留言要么投出去了、要么已经因为节点
// 结束被标出来了，撤回只会伪造一个「这条没说过」的事实。
//
// 更新带状态条件，所以并发投递不会把刚投出去的留言撤成 withdrawn；投影（outbox）
// 同事务更新，否则 pending_deliveries 会继续把撤回的行算成排队。
func (s *TaskStore) WithdrawWorkflowComment(ctx context.Context, taskID, commentID string) error {
	now := s.now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`UPDATE continue_requests SET status=?, updated_at=?
		 WHERE task_id=? AND comment_id=? AND status IN (?,?)`,
		ContinueRequestWithdrawn, now, taskID, commentID,
		ContinueRequestQueued, ContinueRequestPendingPhase)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrCommentNotWithdrawable
	}
	// outbox_items 没有 comment_id 列；投影行的主键就是 "ob-"+commentID（与
	// SetWorkflowCommentStatus 同一口径）。
	if _, err := tx.ExecContext(ctx,
		`UPDATE outbox_items SET status=?, updated_at=? WHERE task_id=? AND id=?`,
		ContinueRequestWithdrawn, now, taskID, "ob-"+commentID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM message_queue WHERE task_id=? AND target_kind=? AND idempotency_key=?`, taskID, MessageTargetNode, "node:"+commentID); err != nil {
		return err
	}
	return tx.Commit()
}
