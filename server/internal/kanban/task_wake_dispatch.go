package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"
)

// RunTaskWakes 由工作区启动一次。更新信号可合并，启动和低频补扫直接查
// 持久等待及当前执行事实，覆盖重启、通知丢失和没有新输出的停滞。
func (s *Service) RunTaskWakes(ctx context.Context, user string, changes <-chan struct{}, deliver TaskWakeDelivery) {
	if user == "" || s == nil || s.Roots == nil || deliver == nil {
		return
	}
	for ctx.Err() == nil {
		for _, root := range s.Roots.ListRoots() {
			if ctx.Err() != nil {
				return
			}
			store, err := s.taskStore(root.ID)
			if err == nil {
				err = s.sweepTaskWake(ctx, store, user, time.Now().UTC(), deliver)
			}
			if err != nil && ctx.Err() == nil {
				log.Printf("[task-wake] root=%s: %v", root.ID, err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		case <-changes:
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func (s *Service) sweepTaskWake(ctx context.Context, store *TaskStore, user string, now time.Time, deliver TaskWakeDelivery) error {
	rows, err := store.taskWakeRows(ctx, user)
	if err != nil {
		return err
	}
	var routed []routedTaskWakeRow
	var errs []error
	for _, r := range rows {
		ready, err := s.observeTaskWake(ctx, store, &r, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("task %s: %w", r.TaskID, err))
			continue
		}
		if !ready {
			continue
		}
		route, ok, err := s.routeTaskWake(ctx, store, r.TaskID)
		if err != nil {
			errs = append(errs, fmt.Errorf("task %s: %w", r.TaskID, err))
			continue
		}
		if !ok {
			continue
		}
		routed = append(routed, routedTaskWakeRow{row: r, route: route})
	}
	if err := s.dispatchRoutedTaskWakes(ctx, store, routed, now, deliver); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (s *Service) observeTaskWake(ctx context.Context, store *TaskStore, r *taskWakeRow, now time.Time) (bool, error) {
	version, closed, err := s.taskWakeFact(ctx, store, r, now)
	if err != nil {
		return false, err
	}
	p := store.ProjectWait()
	p.now = func() time.Time { return now }
	if r.wakeID != "" {
		// 旧 Run、已解决的提问和过期错误不再投递。重新登记后下一拍以最新事实结算。
		if closed || version != r.cursor {
			return false, store.settleTaskWakes(ctx, []taskWakeRow{*r}, r.request, now, TaskWakeClosed, !closed, "")
		}
		return !parseProjectWaitTime(r.due).After(now), nil
	}
	if closed {
		_, _, err := p.CancelWait(ctx, r.waitID, "task inactive")
		return false, err
	}
	if version == "" {
		if r.cursor != "" {
			_, err = store.db.ExecContext(ctx, "UPDATE project_waits SET cursor='' WHERE wait_id=? AND status='waiting' AND cursor=?", r.waitID, r.cursor)
		}
		return false, err
	}
	if version == r.cursor {
		return false, nil
	}
	status := ProjectWaitObservationException
	if r.Reason == "success" || r.Reason == "review" {
		status = ProjectWaitObservationSatisfied
	}
	_, changed, err := p.ApplyObservation(ctx, r.waitID, "change", ProjectWaitObservation{
		SourceKind: taskWakeSource, SourceID: r.TaskID, ChangeVersion: version, RunID: r.RunID, Reason: r.Reason, Status: status,
	})
	if err != nil || !changed {
		return false, err
	}
	r.cursor = version
	r.wakeID = projectWaitWakeupID(r.waitID, taskWakeSource, r.TaskID, version)
	return true, nil
}

// 每批只对应一个账号、根和会话。claimed_by 保留原请求号，重启后先找原
// 回合回执；只有明确未提交的忙碌回执才允许拆批重新合并。
func (store *TaskStore) dispatchTaskWake(ctx context.Context, rows []taskWakeRow, now time.Time, deliver TaskWakeDelivery) error {
	first := rows[0]
	b := TaskWakeBatch{TaskWakeTarget: first.target, RootID: store.root.ID, RequestID: first.request}
	if b.RequestID == "" {
		b.RequestID = newID("taskwake")
		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, r := range rows {
			stamp := formatProjectWaitTime(now)
			if err := updateTaskWake(ctx, tx, `UPDATE project_wait_wakeups SET status='claimed',claimed_by=?,claimed_at=?,updated_at=?
 WHERE wakeup_id=? AND status='pending' AND claimed_by=''`, b.RequestID, stamp, stamp, r.wakeID); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	for i := range rows {
		rows[i].RootID = store.root.ID
		if rows[i].Version == "" && rows[i].Phase != "" {
			rows[i].Version = rows[i].cursor
		}
		b.Events = append(b.Events, rows[i].TaskWakeEvent)
	}
	result, err := deliver(ctx, b)
	if err != nil {
		// 错误正文可能含有会话内容。账本只保留错误类别。
		return errors.Join(err, store.settleTaskWakes(ctx, rows, b.RequestID, now, TaskWakeSubmitted, false, "delivery unavailable"))
	}
	if result == TaskWakeSubmitted {
		return nil
	}
	return store.settleTaskWakes(ctx, rows, b.RequestID, now, result, false, "")
}

func updateTaskWake(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return errors.New("task wake: claim changed")
	}
	return err
}

// 回执和下次等待同事务提交。错误、待确认和停滞不是 Task 终态，处理后
// 继续观察同一任务；游标抑制未变化的重复通知。
func (store *TaskStore) settleTaskWakes(ctx context.Context, rows []taskWakeRow, request string, now time.Time, result TaskWakeResult, rearm bool, failure string) error {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stamp := formatProjectWaitTime(now)
	for _, r := range rows {
		switch result {
		case TaskWakeBusy:
			err = updateTaskWake(ctx, tx, `UPDATE project_wait_wakeups SET status='pending',claimed_by='',claimed_at='',updated_at=?
 WHERE wakeup_id=? AND status='claimed' AND claimed_by=?`, stamp, r.wakeID, request)
		case TaskWakeSubmitted:
			due := now.Add((5 * time.Second) << min(r.attempts, 6))
			err = updateTaskWake(ctx, tx, `UPDATE project_wait_wakeups SET attempts=attempts+1,due_at=?,last_error=?,updated_at=?
 WHERE wakeup_id=? AND status='claimed' AND claimed_by=?`, formatProjectWaitTime(due), failure, stamp, r.wakeID, request)
		case TaskWakeClosed, TaskWakeDelivered:
			state, cursor := "cancelled", ""
			if result == TaskWakeDelivered {
				state, cursor = "done", r.cursor
			}
			err = updateTaskWake(ctx, tx, `UPDATE project_wait_wakeups SET status=?,completed_at=?,updated_at=?,last_error=''
 WHERE wakeup_id=? AND status IN ('pending','claimed') AND claimed_by=?`, state, stamp, stamp, r.wakeID, request)
			if err == nil && result == TaskWakeDelivered && r.Phase != "" {
				err = store.taskWakeStallDeliver(ctx, tx, r.TaskWakeEvent, now)
			}
			if err == nil && (rearm || result == TaskWakeDelivered && r.Reason != "success" && r.Reason != "task_failed") {
				err = store.ProjectWait().registerTaskWake(ctx, tx, store.root.ID, r.TaskID, r.target, cursor, now)
			}
		default:
			return errors.New("task wake: unknown delivery state")
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
