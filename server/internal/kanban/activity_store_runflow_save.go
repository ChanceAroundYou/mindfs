package kanban

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// UpdateStatusFrom 是条件状态推进：只有当前状态等于 from 才落到 to。
// Runflow 另存审批用它把「待批准 → 决议中」做成原子 claim——并发决议只有一个
// 能翻转成功，从而保证批准恰好创建一个 Workflow。返回 false 表示别人已经动过。
func (s *ActivityStore) UpdateStatusFrom(ctx context.Context, id, from, to string, summary *string) (bool, error) {
	from = strings.TrimSpace(from)
	to = strings.TrimSpace(to)
	if !activityStatuses[from] || !activityStatuses[to] {
		return false, fmt.Errorf("%w: %q → %q", ErrInvalidActivityStatus, from, to)
	}
	id = strings.TrimSpace(id)
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	completedAt := ""
	if activityStatusTerminal(to) {
		completedAt = nowStr
	}
	var (
		res sql.Result
		err error
	)
	if activityStatusTerminal(to) {
		if summary != nil {
			res, err = s.db.ExecContext(ctx,
				`UPDATE task_activities SET status = ?, summary = ?, updated_at = ?, completed_at = ? WHERE id = ? AND status = ?`,
				to, truncateSummary(*summary), nowStr, completedAt, id, from)
		} else {
			res, err = s.db.ExecContext(ctx,
				`UPDATE task_activities SET status = ?, updated_at = ?, completed_at = ? WHERE id = ? AND status = ?`,
				to, nowStr, completedAt, id, from)
		}
	} else if summary != nil {
		res, err = s.db.ExecContext(ctx,
			`UPDATE task_activities SET status = ?, summary = ?, updated_at = ? WHERE id = ? AND status = ?`,
			to, truncateSummary(*summary), nowStr, id, from)
	} else {
		res, err = s.db.ExecContext(ctx,
			`UPDATE task_activities SET status = ?, updated_at = ? WHERE id = ? AND status = ?`,
			to, nowStr, id, from)
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// ListRunningWorkflowPublishCards 返回所有停在「决议中」（running）的待批准卡。
// 正常路径下 running 只是决议 goroutine 的短暂中间态；进程重启会带走那个
// goroutine，这类卡从此没人再推进。启动结算把它当候选，谁真的死了由结算
// 路径按 payload 判定。
func (s *ActivityStore) ListRunningWorkflowPublishCards(ctx context.Context) ([]*TaskActivity, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+activitySelectColumns+` FROM task_activities
		 WHERE type = ? AND status = ? ORDER BY created_at ASC, rowid ASC`,
		ActivityTypeWorkflowPublish, ActivityStatusRunning)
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

// UpdatePayload 覆写活动载荷。Runflow 另存批准把创建出的 Workflow id 记回卡片，
// 重复批准据此幂等返回，而不是再建一份定义。
func (s *ActivityStore) UpdatePayload(ctx context.Context, id, payloadJSON string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("activity id required")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE task_activities SET payload_json = ?, updated_at = ? WHERE id = ?`,
		payloadJSON, time.Now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return err
	}
	return ensureActivityUpdated(res, id)
}
