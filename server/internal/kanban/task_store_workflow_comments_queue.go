package kanban

import (
	"context"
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
	if err := row.Scan(&r.RequestID, &r.TaskID, &r.CommentID, &r.Status, &r.NodeRunID, &r.SessionKey, &created, &updated); err != nil {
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
		        cr.created_at
		 FROM continue_requests cr
		 WHERE cr.task_id=? AND cr.status IN (?,?)
		 ORDER BY cr.created_at ASC, cr.request_id ASC`,
		strings.TrimSpace(taskID), ContinueRequestQueued, ContinueRequestPendingPhase)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []workflowCommentRow
	for rows.Next() {
		var r workflowCommentRow
		var created string
		if err := rows.Scan(&r.RequestID, &r.CommentID, &r.Status, &r.NodeRunID, &r.SessionKey, &r.Body, &created); err != nil {
			return nil, err
		}
		r.CreatedAt = parseDBTime(created)
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetWorkflowCommentStatus updates both the canonical ContinueRequest and its
// outbox projection. Optionally (re)binds node/session in the same statement.
func (s *TaskStore) SetWorkflowCommentStatus(ctx context.Context, taskID, commentID, status, nodeRunID, sessionKey string) error {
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
		status, nodeRunID, sessionKey, now, taskID, commentID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO outbox_items(id,task_id,request_id,node_run_id,session_key,message,status,created_at,updated_at)
		 VALUES(?,?,?,?,?,COALESCE((SELECT message FROM continue_requests WHERE task_id=? AND comment_id=?),''),?,?,?)
		 ON CONFLICT(id) DO UPDATE SET node_run_id=excluded.node_run_id,session_key=excluded.session_key,message=excluded.message,status=excluded.status,updated_at=excluded.updated_at`,
		"ob-"+commentID, taskID, commentID, nodeRunID, sessionKey, taskID, commentID, status, now, now); err != nil {
		return err
	}
	if nodeRunID != "" {
		if _, err := tx.ExecContext(ctx,
			`UPDATE task_activities SET node_run_id=? WHERE task_id=? AND id=?`, nodeRunID, taskID, commentID); err != nil {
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
		if err := s.SetWorkflowCommentStatus(ctx, taskID, r.CommentID, ContinueRequestBlocked, r.NodeRunID, r.SessionKey); err != nil {
			return fmt.Errorf("block comment %s: %w", r.CommentID, err)
		}
	}
	return nil
}
