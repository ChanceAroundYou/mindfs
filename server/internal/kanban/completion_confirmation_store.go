package kanban

import (
	"context"
	"time"
)

// CompletionConfirmation 是用户对一条 needs_user 完成缺口的确认。
// 它属于完成证据：确认后由完成门消费，任务不会因为缺口「机器判不了」而
// 永远停在 waiting_user。
type CompletionConfirmation struct {
	TaskID      string
	RunID       string
	ItemID      string
	Note        string
	ConfirmedAt time.Time
}

// UpsertCompletionConfirmation 写入或刷新一条用户确认。同一 (task, run, item)
// 只有一条记录，重复确认以最后一次为准。
func (s *TaskStore) UpsertCompletionConfirmation(ctx context.Context, taskID, runID, itemID, note string) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO task_completion_confirmations (task_id, run_id, item_id, note, confirmed_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(task_id, run_id, item_id) DO UPDATE SET
	note = excluded.note,
	confirmed_at = excluded.confirmed_at`,
		taskID, runID, itemID, note, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// ListCompletionConfirmations 读出某一轮任务完成门消费的用户确认。
func (s *TaskStore) ListCompletionConfirmations(ctx context.Context, taskID, runID string) ([]CompletionConfirmation, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT task_id, run_id, item_id, note, confirmed_at
FROM task_completion_confirmations
WHERE task_id = ? AND run_id = ?
ORDER BY item_id`,
		taskID, runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []CompletionConfirmation
	for rows.Next() {
		var row CompletionConfirmation
		var stamp string
		if err := rows.Scan(&row.TaskID, &row.RunID, &row.ItemID, &row.Note, &stamp); err != nil {
			return nil, err
		}
		if parsed, err := time.Parse(time.RFC3339Nano, stamp); err == nil {
			row.ConfirmedAt = parsed
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
