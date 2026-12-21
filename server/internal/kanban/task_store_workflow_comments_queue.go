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

// ListOpenWorkflowComments 按 FIFO 返回尚未送达的留言。已绑定目标的行带着它
// 必须送达的节点与会话；pending_phase 的行可见，但不会被收敛引擎投递。
// DeliveryID 就是队列投递 ID —— 留言只有一份，不再有第二份投影。
func (s *TaskStore) ListOpenWorkflowComments(ctx context.Context, taskID string) ([]workflowCommentRow, error) {
	const keyPrefix = "node:"
	type row struct {
		id, key, state                string
		runID, graphNodeID, nodeRunID string
		sessionKey                    string
		version                       int64
		created, body                 string
	}
	var rows []row
	// 正文真值是 message_queue.body（新运行时入队即带正文）；task_activities
	// 子查询只兜底历史迁移里正文为空的旧行（兼容旧库，只读）。
	qrows, err := s.db.QueryContext(ctx, `
		SELECT q.id, q.idempotency_key, q.state, q.runflow_id, q.node_id, q.node_run_id,
		       q.binding_version, q.target_session_key, q.created_at,
		       CASE WHEN q.body <> '' THEN q.body
		            ELSE COALESCE((SELECT a.body FROM task_activities a
		                             WHERE a.task_id = q.task_id
		                               AND a.id = substr(q.idempotency_key, length(?)+1)), '')
		       END
		FROM message_queue q
		WHERE q.task_id = ? AND q.target_kind = ? AND q.state IN (?, ?)
		ORDER BY q.seq ASC, q.created_at ASC, q.id ASC`,
		keyPrefix, taskID, MessageTargetNode, MessageStateQueued, MessageStatePendingPhase)
	if err != nil {
		return nil, err
	}
	for qrows.Next() {
		var r row
		if err := qrows.Scan(&r.id, &r.key, &r.state, &r.runID, &r.graphNodeID, &r.nodeRunID,
			&r.version, &r.sessionKey, &r.created, &r.body); err != nil {
			qrows.Close()
			return nil, err
		}
		rows = append(rows, r)
	}
	if err := qrows.Err(); err != nil {
		qrows.Close()
		return nil, err
	}
	qrows.Close()

	out := make([]workflowCommentRow, 0, len(rows))
	for _, r := range rows {
		// node_run_id 记着绑定的那次 attempt；存量行没记才反查。反查要在游标
		// 关掉之后做，别在开着游标时再发查询。
		nodeRunID := r.nodeRunID
		if nodeRunID == "" {
			nodeRunID = commentQueueRunflowNodeTx(ctx, s.db, r.runID, r.graphNodeID, r.version, r.sessionKey)
		}
		out = append(out, workflowCommentRow{
			DeliveryID:    r.id,
			CommentID:     strings.TrimPrefix(r.key, keyPrefix),
			Status:        commentStatusFromState(MessageState(r.state)),
			RunflowNodeID: nodeRunID,
			SessionKey:    r.sessionKey,
			Body:          r.body,
			CreatedAt:     parseDBTime(r.created),
		})
	}
	return out, nil
}

// SetWorkflowCommentStatus 把一条留言落到目标状态。queued / pending_phase /
// needs_user / blocked / unknown 留在队列里；consumed / withdrawn /
// delivery_failed / steer 结算都是「已经不再等投递」，直接删行 ——
// 表里只保存尚未消费的留言。
func (s *TaskStore) SetWorkflowCommentStatus(ctx context.Context, taskID, commentID, status, runflowNodeID, sessionKey string) error {
	taskID = strings.TrimSpace(taskID)
	commentID = strings.TrimSpace(commentID)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	queue := s.MessageQueueTx(tx)
	switch status {
	case ContinueRequestConsumed, ContinueRequestWithdrawn, ContinueRequestDeliveryFailed,
		CommentStatusSteerSent, CommentStatusSteerConfirmed:
		if _, err := queue.DiscardMessage(ctx, commentQueueID(commentID)); err != nil {
			return err
		}
	default:
		state, ok := commentStateFromStatus(status)
		if !ok {
			return fmt.Errorf("comment %s: unknown status %q", commentID, status)
		}
		runflowNodeID = strings.TrimSpace(runflowNodeID)
		bindingVersion := int64(0)
		runID, nodeID := "", ""
		if runflowNodeID != "" {
			runID = runflowRunIDTx(ctx, tx, runflowNodeID)
			bindingVersion = runflowNodeBindingVersionTx(ctx, tx, runflowNodeID)
			// 队列行存图节点 id，入参是一次 attempt 的 runflow_nodes.id。
			nodeID = runflowGraphNodeIDTx(ctx, tx, runflowNodeID)
			if nodeID == "" {
				nodeID = runflowNodeID
			}
		}
		retargeted, err := queue.RetargetMessage(ctx, commentQueueID(commentID),
			runID, nodeID, runflowNodeID, sessionKey, bindingVersion, state)
		if err != nil {
			return err
		}
		if !retargeted {
			return ErrCommentNotFound
		}
		if runflowNodeID != "" {
			if _, err := tx.ExecContext(ctx,
				`UPDATE task_activities SET run_id=?, node_run_id=? WHERE task_id=? AND id=?`,
				runID, runflowNodeID, taskID, commentID); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// runflowRunIDTx 取一次 attempt 所属的 workflow 运行。
func runflowRunIDTx(ctx context.Context, q rowQuerier, runflowNodeID string) string {
	var runID string
	_ = q.QueryRowContext(ctx, `SELECT run_id FROM runflow_nodes WHERE id=?`, runflowNodeID).Scan(&runID)
	return runID
}

// BlockWorkflowCommentQueue 把每条未送达的留言标 blocked。它不删行：活动流保留
// 用户的留言，状态说明系统没投出去。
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
// 只有 queued / pending_phase 能撤：这两种状态意味着正文还没进过任何会话。
// 其余状态（已投出、失败、等用户）撤回只会伪造一个「这条没说过」的事实。
func (s *TaskStore) WithdrawWorkflowComment(ctx context.Context, taskID, commentID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`DELETE FROM message_queue
		 WHERE task_id=? AND target_kind=? AND idempotency_key=? AND state IN (?,?)`,
		strings.TrimSpace(taskID), MessageTargetNode, commentQueueKey(commentID),
		string(MessageStateQueued), string(MessageStatePendingPhase))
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
	return tx.Commit()
}
