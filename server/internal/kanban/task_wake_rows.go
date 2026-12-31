package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
)

// 只取本账户、本根的派发等待。设备库还包含其他项目、其他类型的等待。
// 先关 rows 再查任务，兼容 SQLite 单连接。
func (store *TaskStore) taskWakeRows(ctx context.Context, user string) ([]taskWakeRow, error) {
	if err := store.ProjectWait().ensure(); err != nil {
		return nil, err
	}
	return store.taskWakeRowsFor(ctx, store.db, user, "")
}

func (store *TaskStore) taskWakeRowsFor(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, user, task string) ([]taskWakeRow, error) {
	args := []any{store.root.ID, "task-wake:" + user, taskWakeRoute, "project-task-wake:" + user, taskWakeSource}
	// A filtered idle item keeps its original claim identity even after the
	// consumption transaction restores the acknowledged subscription cursor.
	query := `SELECT w.wait_id,w.session_key,c.source_id,
 CASE WHEN q.run_id='' AND q.change_version=w.trigger_change_version AND w.trigger_evidence_json<>'' THEN q.change_version ELSE w.cursor END,
 COALESCE(q.wakeup_id,''),COALESCE(q.claimed_by,''),COALESCE(q.due_at,''),COALESCE(q.attempts,0),COALESCE(q.reason,''),w.target_json
 FROM project_waits w
 JOIN project_wait_conditions c ON c.wait_id=w.wait_id AND c.condition_id='change' AND c.source_kind='task_change'
 LEFT JOIN project_wait_wakeups q ON w.wait_id=q.wait_id
 WHERE w.task_id='' AND w.root_id=? AND ((w.owner_ref=? AND w.target_json=?) OR w.owner_ref=?) AND w.paused=0 AND w.session_key!=''
 AND (w.status='waiting' OR (q.source_kind=? AND q.status IN ('pending','claimed')))
`
	if task != "" {
		query += " AND c.source_id=?"
		args = append(args, task)
	}
	rows, err := q.QueryContext(ctx, query+" ORDER BY w.session_key,w.created_at,w.wait_id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []taskWakeRow
	for rows.Next() {
		var r taskWakeRow
		r.target.UserID = user
		var target string
		if err := rows.Scan(&r.waitID, &r.target.SessionKey, &r.TaskID, &r.cursor, &r.wakeID, &r.request, &r.due, &r.attempts, &r.claimedReason, &target); err != nil {
			return nil, err
		}
		if target != taskWakeRoute {
			var p projectTaskWakeTarget
			if json.Unmarshal([]byte(target), &p) != nil || p.Kind != "project_task_wake" {
				continue
			}
			r.project, r.projectTarget = &p, []byte(target)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
