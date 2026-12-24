package kanban

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// ConfirmProcessed 只在消费之后记录实际处理证据；consumer 与处理分别取证，
// 只有落库的 processed 收据才能让等待方判定已经完成。
func (i *ProjectInboxStore) ConfirmProcessed(ctx context.Context, req ProjectInboxProcessRequest) (ProjectInboxReceipt, bool, error) {
	req.RequestID = strings.TrimSpace(req.RequestID)
	if req.RequestID == "" {
		return ProjectInboxReceipt{}, false, projectInboxInvalid("request id required")
	}
	if strings.TrimSpace(req.Evidence) == "" {
		return ProjectInboxReceipt{}, false, projectInboxInvalid("process evidence required")
	}
	if err := i.ensureSchema(); err != nil {
		return ProjectInboxReceipt{}, false, err
	}
	return i.inTxResult(ctx, func(tx *sql.Tx) (ProjectInboxReceipt, bool, error) {
		row, err := loadProjectInboxRow(ctx, tx, req.RequestID)
		if err != nil {
			return ProjectInboxReceipt{}, false, err
		}
		switch row.receipt.State {
		case ProjectInboxProcessed:
			return row.receipt, false, nil
		case ProjectInboxRevoked:
			return ProjectInboxReceipt{}, false, fmt.Errorf("%w: %s", ErrProjectInboxRevoked, req.RequestID)
		case ProjectInboxReceived:
			return ProjectInboxReceipt{}, false, fmt.Errorf("%w: %s", ErrProjectInboxNotConsumed, req.RequestID)
		case ProjectInboxConsumed:
		default:
			return ProjectInboxReceipt{}, false, projectInboxInvalid("unknown inbox state %q", row.receipt.State)
		}
		now := i.clockNow()
		res, err := tx.ExecContext(ctx, `
UPDATE project_inbox_messages
SET state='processed', process_evidence=?, processed_at=?
WHERE request_id=? AND state='consumed'`,
			req.Evidence, formatProjectTime(now), req.RequestID)
		if err != nil {
			return ProjectInboxReceipt{}, false, fmt.Errorf("project inbox: mark processed: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return ProjectInboxReceipt{}, false, fmt.Errorf("project inbox: mark processed affected: %w", err)
		}
		if affected == 0 {
			return ProjectInboxReceipt{}, false, fmt.Errorf("project inbox: process race for %s", req.RequestID)
		}
		row.receipt.State = ProjectInboxProcessed
		row.receipt.ProcessEvidence = req.Evidence
		row.receipt.ProcessedAt = now
		return row.receipt, true, nil
	})
}

// RevokeTask 在任务终态撤权：未处理（received/consumed）的收件行变为 revoked，
// 同时移除这些行尚未投递的任务队列行；之后的重传只返回原 revoked 收据，
// 迟到消费/处理一律拒绝，不重开工。已 processed 的行保持完成证据不动。
func (i *ProjectInboxStore) RevokeTask(ctx context.Context, rootID, taskID, reason string) (int64, error) {
	rootID = strings.TrimSpace(rootID)
	taskID = strings.TrimSpace(taskID)
	if rootID == "" || taskID == "" {
		return 0, projectInboxInvalid("root id and task id required")
	}
	if err := i.ensureSchema(); err != nil {
		return 0, err
	}
	return i.revokeWhere(ctx, `root_id=? AND task_id=?`, []any{rootID, taskID}, reason)
}

// RevokeScope 撤销完全命中 scope 的收件行（用于会话/项目范围的终态撤权）。
func (i *ProjectInboxStore) RevokeScope(ctx context.Context, scope ProjectInboxScope, reason string) (int64, error) {
	scope = normalizeProjectInboxScope(scope)
	if err := validateProjectInboxScope(scope); err != nil {
		return 0, err
	}
	if err := i.ensureSchema(); err != nil {
		return 0, err
	}
	return i.revokeWhere(ctx, `root_id=? AND project_id=? AND session_key=? AND task_id=?`,
		[]any{scope.RootID, scope.ProjectID, scope.SessionKey, scope.TaskID}, reason)
}

func (i *ProjectInboxStore) revokeWhere(ctx context.Context, where string, args []any, reason string) (int64, error) {
	var affected int64
	err := i.runTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT queue_message_id FROM project_inbox_messages WHERE `+
			where+` AND state IN ('received','consumed') AND queue_message_id != ''`, args...)
		if err != nil {
			return fmt.Errorf("project inbox: collect revoked queue rows: %w", err)
		}
		var queueIDs []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return fmt.Errorf("project inbox: scan revoked queue row: %w", err)
			}
			queueIDs = append(queueIDs, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("project inbox: iterate revoked queue rows: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("project inbox: close revoked queue rows: %w", err)
		}
		now := formatProjectTime(i.clockNow())
		res, err := tx.ExecContext(ctx, `UPDATE project_inbox_messages SET state='revoked', revoke_reason=?, revoked_at=? WHERE `+
			where+` AND state IN ('received','consumed')`,
			append([]any{reason, now}, args...)...)
		if err != nil {
			return fmt.Errorf("project inbox: revoke rows: %w", err)
		}
		affected, err = res.RowsAffected()
		if err != nil {
			return fmt.Errorf("project inbox: revoke affected: %w", err)
		}
		q := i.queueTx(tx)
		for _, id := range queueIDs {
			if _, err := q.DiscardMessage(ctx, id); err != nil {
				return fmt.Errorf("project inbox: discard revoked queue row: %w", err)
			}
		}
		return nil
	})
	return affected, err
}

// GetReceipt 按请求号返回当前收据，供发送端补查与 4a 注册后回读已处理结果。
func (i *ProjectInboxStore) GetReceipt(ctx context.Context, requestID string) (ProjectInboxReceipt, error) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return ProjectInboxReceipt{}, projectInboxInvalid("request id required")
	}
	if err := i.ensureSchema(); err != nil {
		return ProjectInboxReceipt{}, err
	}
	row, err := loadProjectInboxRow(ctx, i.exec, requestID)
	if err != nil {
		return ProjectInboxReceipt{}, err
	}
	return row.receipt, nil
}

// ListReceipts 按稳定入站顺序列出 root 内符合 scope 过滤与状态的收据；
// scope 里留空的字段不参与过滤，state 留空返回全部状态。
func (i *ProjectInboxStore) ListReceipts(ctx context.Context, scope ProjectInboxScope, state ProjectInboxState) ([]ProjectInboxReceipt, error) {
	scope = normalizeProjectInboxScope(scope)
	if scope.RootID == "" {
		return nil, projectInboxInvalid("root id required")
	}
	if state != "" {
		switch state {
		case ProjectInboxReceived, ProjectInboxConsumed, ProjectInboxProcessed, ProjectInboxRevoked:
		default:
			return nil, projectInboxInvalid("unknown inbox state %q", state)
		}
	}
	if err := i.ensureSchema(); err != nil {
		return nil, err
	}
	query := `SELECT ` + projectInboxColumns + ` FROM project_inbox_messages WHERE root_id=?`
	args := []any{scope.RootID}
	for _, filter := range []struct{ column, value string }{
		{"project_id", scope.ProjectID}, {"session_key", scope.SessionKey}, {"task_id", scope.TaskID},
	} {
		if filter.value != "" {
			query += ` AND ` + filter.column + `=?`
			args = append(args, filter.value)
		}
	}
	if state != "" {
		query += ` AND state=?`
		args = append(args, string(state))
	}
	query += ` ORDER BY received_at ASC, request_id ASC`
	rows, err := i.exec.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("project inbox: list receipts: %w", err)
	}
	defer rows.Close()
	var out []ProjectInboxReceipt
	for rows.Next() {
		row, err := scanProjectInboxRow(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("project inbox: scan receipt: %w", err)
		}
		out = append(out, row.receipt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("project inbox: iterate receipts: %w", err)
	}
	return out, nil
}
