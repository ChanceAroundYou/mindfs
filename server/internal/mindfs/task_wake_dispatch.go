package mindfs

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
	var errs []error
	if err := s.flushProjectDeliveryReviewNotifications(ctx, store); err != nil {
		errs = append(errs, err)
	}
	if err := s.recoverProjectTaskWake(ctx, store, user, now); err != nil {
		errs = append(errs, err)
	}
	rows, err := store.taskWakeRows(ctx, user)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	var routed []routedTaskWakeRow
	for _, r := range rows {
		handled, err := s.drainFrozenTaskWake(ctx, store, &r, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("task %s: %w", r.TaskID, err))
			continue
		}
		if handled {
			continue
		}
		if r.project != nil {
			// Complete an already claimed legacy observer before enabling its
			// replacement, so a cutover cannot duplicate an in-flight effect.
			pending := false
			for _, old := range rows {
				if old.project == nil && old.TaskID == r.TaskID && old.wakeID != "" {
					pending = true
					break
				}
			}
			if pending && r.wakeID == "" {
				continue
			}
			route, ok, err := s.routeTaskWake(ctx, store, r.TaskID)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if !ok || route.kind != taskWakeRouteProject || route.state.Generation != r.project.Generation || route.main.ProjectID != r.project.ProjectID || route.main.Revision != r.project.Revision || route.main.SessionKey != r.target.SessionKey {
				continue
			}
			status := s.taskPilotStatus(ctx, route.main, r.TaskID)
			if !status.Eligible || status.TaskID != r.TaskID {
				continue
			}
		} else {
			// A project subscription supersedes the ordinary-session observer while
			// the project owns this task; preserve ordinary waits for a later rollback.
			skip := false
			for _, p := range rows {
				if p.project != nil && p.TaskID == r.TaskID {
					route, ok, _ := s.routeTaskWake(ctx, store, r.TaskID)
					if ok && route.kind == taskWakeRouteProject && route.state.Generation == p.project.Generation {
						skip = true
					}
					break
				}
			}
			if skip && r.wakeID == "" {
				continue
			}
		}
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
	// 并发闸补位拍：释放后的事件驱动补位也在这里兜底（重启重入与丢失通知），
	// 主路径由 UpdateTaskStatus 的释放钩子即时触发。
	if err := s.projectExecQueueTick(ctx, store, now); err != nil {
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
	// Legacy cursors did not record generations. Only redeliver when the
	// current execution demonstrably started after the old observation.
	if r.legacyVersion != "" && r.cursor == r.legacyVersion && version != r.cursor {
		var observed string
		err := store.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(created_at),'') FROM project_wait_wakeups
 WHERE root_id=? AND owner_ref=(SELECT owner_ref FROM project_waits WHERE wait_id=?)
 AND session_key=? AND source_kind=? AND source_id=? AND change_version=? AND status IN ('done','pending','claimed')`,
			store.root.ID, r.waitID, r.target.SessionKey, taskWakeSource, r.TaskID, r.cursor).Scan(&observed)
		if err != nil {
			return false, err
		}
		oldTime := parseProjectWaitTime(observed)
		if oldTime.IsZero() || r.executionStarted.IsZero() || !r.executionStarted.After(oldTime) {
			if r.wakeID != "" {
				// Replay the exact pre-upgrade payload for an already submitted claim.
				version, r.Version, r.Attempt = r.cursor, "", ""
			} else {
				res, err := store.db.ExecContext(ctx, "UPDATE project_waits SET cursor=? WHERE wait_id=? AND status='waiting' AND cursor=?", version, r.waitID, r.cursor)
				if err != nil {
					return false, err
				}
				n, err := res.RowsAffected()
				if err != nil {
					return false, err
				}
				if n == 0 {
					return false, nil
				}
				r.cursor = version
			}
		}
	}
	if r.wakeID != "" {
		// 旧 Run、已解决的提问和过期错误不再投递。重新登记后下一拍以最新事实结算。
		if closed || version != r.cursor {
			handled, err := s.drainChangedProjectTaskWake(ctx, store, r, now, !closed)
			if err != nil || handled {
				return false, err
			}
			hold, err := taskWakeFrozenClaimHold(ctx, store, r)
			if err != nil {
				return false, err
			}
			if hold {
				return false, nil
			}
			return false, store.settleTaskWakes(ctx, []taskWakeRow{*r}, r.request, now, TaskWakeClosed, !closed, "")
		}
		return !parseProjectWaitTime(r.due).After(now), nil
	}
	if closed {
		_, _, err := p.CancelWait(ctx, r.waitID, "task inactive")
		return false, err
	}
	if version == "" || r.project != nil && r.RunID == "" && projectIdleRemainder(r.cursor, version) {
		if r.cursor != "" {
			_, err = store.db.ExecContext(ctx, "UPDATE project_waits SET cursor=? WHERE wait_id=? AND status='waiting' AND cursor=?", version, r.waitID, r.cursor)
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
		EvidenceJSON: projectWakeEvidence(r),
	})
	if err != nil || !changed {
		return false, err
	}
	r.cursor = version
	r.wakeID = projectWaitWakeupID(r.waitID, taskWakeSource, r.TaskID, version)
	return true, nil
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
	if err = store.settleTaskWakesTx(ctx, tx, rows, request, now, result, rearm, failure); err != nil {
		return err
	}
	return tx.Commit()
}

func (store *TaskStore) settleTaskWakesTx(ctx context.Context, tx *sql.Tx, rows []taskWakeRow, request string, now time.Time, result TaskWakeResult, rearm bool, failure string) error {
	var err error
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
				if r.project != nil {
					err = store.ProjectWait().rearmProjectTaskWake(ctx, tx, store.root.ID, r.TaskID, r, cursor, now)
				} else {
					err = store.ProjectWait().registerTaskWake(ctx, tx, store.root.ID, r.TaskID, r.target, cursor, now)
				}
			}
		default:
			return errors.New("task wake: unknown delivery state")
		}
		if err != nil {
			return err
		}
	}
	return nil
}
