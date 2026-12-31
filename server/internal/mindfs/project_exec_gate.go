package mindfs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// 项目调度并发闸（Task-306）：同一项目下同时处于 running 的不同 Task 数原子地
// 不超过配置上限（默认 DefaultProjectExecLimit）。语义：
//
//   - 配置：project_dispatch_config 按 (root, project) 存 exec_limit，未配置时用默认值。
//   - 占用：占用 = 该项目在管任务（project_task_routes owner_side='project'）中
//     status='running' 的去重任务数；同一任务重复开始只占一格。
//   - 满额：开始、恢复、返修、答后接续和重启重入统一经 UpdateTaskStatus 的
//     running 写入被闸住，返回 ErrProjectExecLimitReached 并写入 project_exec_queue；
//     提问接收、答复投递与用户沟通不经过该闸，不受影响。
//   - 释放：任务离开 running 时经 onExecRelease 钩子事件驱动补位，不轮询；
//     补位按 queued_at 顺序恰好放行一个，取消、归档或失效的排队任务被跳过并清行。
//   - 恢复：重启后在管任务先被恢复路径置回 pending，首个 sweep 的补位拍按同一
//     上限重新放行；不抢占已在跑的任务（已 running 的写入不受闸影响）。

// DefaultProjectExecLimit 是未配置时同一项目允许同时执行的不同 Task 数。
const DefaultProjectExecLimit = 5

// ErrProjectExecLimitReached 表示项目并发已满：本次开始被排队，不是执行失败。
var ErrProjectExecLimitReached = errors.New("mindfs: project execution concurrency limit reached")

const projectDispatchDDL = `
CREATE TABLE IF NOT EXISTS project_dispatch_config (
	root_id TEXT NOT NULL,
	project_id TEXT NOT NULL,
	exec_limit INTEGER NOT NULL CHECK (exec_limit >= 1),
	updated_at TEXT NOT NULL,
	PRIMARY KEY(root_id, project_id)
);
CREATE TABLE IF NOT EXISTS project_exec_queue (
	root_id TEXT NOT NULL,
	project_id TEXT NOT NULL,
	task_id TEXT NOT NULL,
	queued_at TEXT NOT NULL,
	PRIMARY KEY(root_id, project_id, task_id)
);`

func ensureProjectDispatchSchema(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, projectDispatchDDL)
	return err
}

func (store *TaskStore) ensureDispatchSchema(ctx context.Context) error {
	store.dispatchSchemaMu.Lock()
	defer store.dispatchSchemaMu.Unlock()
	if store.dispatchSchemaOK {
		return nil
	}
	if err := ensureProjectDispatchSchema(ctx, store.db); err != nil {
		return err
	}
	store.dispatchSchemaOK = true
	return nil
}

// SetProjectExecLimit 设置项目并发上限；n 必须 ≥1。
func (s *Service) SetProjectExecLimit(ctx context.Context, rootID, projectID string, n int) error {
	rootID, projectID = strings.TrimSpace(rootID), strings.TrimSpace(projectID)
	if rootID == "" || projectID == "" {
		return errors.New("root id and project id required")
	}
	if n < 1 {
		return fmt.Errorf("project exec limit must be >= 1, got %d", n)
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return err
	}
	if err := ensureProjectDispatchSchema(ctx, store.db); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = store.db.ExecContext(ctx, `
INSERT INTO project_dispatch_config (root_id, project_id, exec_limit, updated_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(root_id, project_id) DO UPDATE SET exec_limit=excluded.exec_limit, updated_at=excluded.updated_at`,
		rootID, projectID, n, now)
	return err
}

func projectExecLimitFor(ctx context.Context, q queryRower, rootID, projectID string) (int, error) {
	var limit int
	err := q.QueryRowContext(ctx, `SELECT exec_limit FROM project_dispatch_config WHERE root_id=? AND project_id=?`,
		rootID, projectID).Scan(&limit)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultProjectExecLimit, nil
	}
	if err != nil {
		return 0, err
	}
	if limit < 1 {
		return DefaultProjectExecLimit, nil
	}
	return limit, nil
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// projectExecProjectOf 返回任务受管的项目；不在任何项目下时 ok=false（不设限）。
func projectExecProjectOf(ctx context.Context, q queryRower, root, taskID string) (string, bool, error) {
	var project, phase, owner string
	err := q.QueryRowContext(ctx, `SELECT project_id,phase,owner_side FROM project_task_routes WHERE root_id=? AND task_id=?`, root, taskID).Scan(&project, &phase, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		var stale bool
		if err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_contexts WHERE root_id=? AND task_id=?) OR EXISTS(SELECT 1 FROM project_route_history WHERE root_id=? AND task_id=?)`, root, taskID, root, taskID).Scan(&stale); err != nil {
			return "", false, err
		}
		if stale {
			return "", false, ErrProjectCutoverBindingMismatch
		}
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if phase != "active" {
		return "", false, ErrProjectCutoverFrozen
	}
	if owner != "project" {
		return "", false, nil
	}
	return project, true, nil
}

func projectExecOccupancy(ctx context.Context, q queryRower, root, projectID, exceptTask string) (int, error) {
	var count int
	err := q.QueryRowContext(ctx, `
SELECT COUNT(*) FROM tasks t
JOIN project_task_routes c ON c.root_id=t.root_id AND c.task_id=t.id AND c.owner_side='project'
WHERE t.root_id=? AND c.project_id=? AND t.status='running' AND t.archived_at='' AND t.id<>?`,
		root, projectID, exceptTask).Scan(&count)
	return count, err
}

// projectExecTablePresent 检查表是否存在：没有项目基建的库（旧库、drill、
// 纯任务 store）不启用并发闸，直接走原路径。
func projectExecTablePresent(ctx context.Context, q queryRower, table string) (bool, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type IN ('table','view') AND name=?`, table).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// admitProjectExecution 在一个 IMMEDIATE 事务里原子判定：满额则登记排队行并返回
// ErrProjectExecLimitReached；不满额则就地完成 running 写入并提交。
// 已在 running 的任务重复开始不占新格、不受闸影响（幂等，不抢占）。
func (store *TaskStore) admitProjectExecution(ctx context.Context, taskID string, completed bool, now time.Time) error {
	stamp := now.UTC().Format(time.RFC3339Nano)
	if err := store.ensureDispatchSchema(ctx); err != nil {
		return err
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id=?`, taskID).Scan(&current); err != nil {
		return err
	}
	if current == StatusRunning {
		if err := store.applyTaskStatusTx(ctx, tx, taskID, StatusRunning, completed, stamp); err != nil {
			return err
		}
		return tx.Commit()
	}
	cutover, err := projectExecTablePresent(ctx, tx, "project_task_routes")
	if err != nil {
		return err
	}
	if !cutover {
		if err := store.applyTaskStatusTx(ctx, tx, taskID, StatusRunning, completed, stamp); err != nil {
			return err
		}
		return tx.Commit()
	}
	project, managed, err := projectExecProjectOf(ctx, tx, store.root.ID, taskID)
	if err != nil {
		return err
	}
	if managed {
		limit, err := projectExecLimitFor(ctx, tx, store.root.ID, project)
		if err != nil {
			return err
		}
		occ, err := projectExecOccupancy(ctx, tx, store.root.ID, project, taskID)
		if err != nil {
			return err
		}
		if occ >= limit {
			// 幂等保序：重复投递（重放、重复唤醒）不刷新队首位置 —— DO UPDATE
			// 刷新 queued_at 会把重放任务推到队尾，持续重放即可饿死队首。
			if _, err := tx.ExecContext(ctx, `
INSERT INTO project_exec_queue (root_id, project_id, task_id, queued_at)
VALUES (?, ?, ?, ?) ON CONFLICT(root_id, project_id, task_id) DO NOTHING`,
				store.root.ID, project, taskID, stamp); err != nil {
				return err
			}
			if err := tx.Commit(); err != nil {
				return err
			}
			return fmt.Errorf("%w: project %s runs %d/%d tasks (task %s queued)", ErrProjectExecLimitReached, project, occ, limit, taskID)
		}
	}
	if err := store.applyTaskStatusTx(ctx, tx, taskID, StatusRunning, completed, stamp); err != nil {
		return err
	}
	return tx.Commit()
}

// applyTaskStatusTx 是 UpdateTaskStatus 的 running 写入部分，事务内执行。
func (store *TaskStore) applyTaskStatusTx(ctx context.Context, tx *sql.Tx, taskID string, status string, completed bool, stamp string) error {
	set := []string{"status = ?", "updated_at = ?"}
	args := []any{status, stamp}
	if status == StatusRunning {
		set = append(set, "started_at = CASE WHEN started_at = '' THEN ? ELSE started_at END")
		args = append(args, stamp)
	}
	if completed {
		set = append(set, "completed_at = ?")
		args = append(args, stamp)
	}
	if !isTerminalStatus(status) {
		set = append(set, "archived_at = ''", "archive_dismissed_at = ''", "completed_at = ''")
	}
	args = append(args, taskID)
	_, err := tx.ExecContext(ctx, `UPDATE tasks SET `+strings.Join(set, ", ")+` WHERE id = ?`, args...)
	return err
}

// projectRepairGateState 让返修路径把「满额排队」与「失败回滚」区分开：
// 命中时事务照常提交（节点已重排），调用方据此跳过立即唤醒。
type projectRepairGateState struct{ hit bool }

type projectRepairGateStateKey struct{}

func repairGateFrom(ctx context.Context) *projectRepairGateState {
	s, _ := ctx.Value(projectRepairGateStateKey{}).(*projectRepairGateState)
	return s
}

// gateProjectExecInTx 在已持有 writer lock 的事务里做同一把闸：受管项目满额时
// 登记排队。带 state 的返修路径命中后提交排队事实、跳过任务状态抬升并标记
// state.hit；不带 state 的调用方命中即返回 ErrProjectExecLimitReached。
func gateProjectExecInTx(ctx context.Context, tx *sql.Tx, taskID string, now time.Time, state *projectRepairGateState) error {
	// 没有项目基建表的库不启用闸（旧库、drill）。
	for _, table := range []string{"project_task_routes", "project_dispatch_config", "project_exec_queue"} {
		present, err := projectExecTablePresent(ctx, tx, table)
		if err != nil {
			return err
		}
		if !present {
			return nil
		}
	}
	var rootID string
	if err := tx.QueryRowContext(ctx, `SELECT root_id FROM tasks WHERE id=?`, taskID).Scan(&rootID); err != nil {
		return err
	}
	project, managed, err := projectExecProjectOf(ctx, tx, rootID, taskID)
	if err != nil || !managed {
		return err
	}
	limit, err := projectExecLimitFor(ctx, tx, rootID, project)
	if err != nil {
		return err
	}
	occ, err := projectExecOccupancy(ctx, tx, rootID, project, taskID)
	if err != nil {
		return err
	}
	if occ < limit {
		return nil
	}
	stamp := now.UTC().Format(time.RFC3339Nano)
	// 幂等保序：返修重放不刷新队首位置（同 admitProjectExecution 的 DO NOTHING）。
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_exec_queue (root_id, project_id, task_id, queued_at)
VALUES (?, ?, ?, ?) ON CONFLICT(root_id, project_id, task_id) DO NOTHING`,
		rootID, project, taskID, stamp); err != nil {
		return err
	}
	if state != nil {
		state.hit = true
		return nil
	}
	return fmt.Errorf("%w: project %s runs %d/%d tasks (task %s queued)", ErrProjectExecLimitReached, project, occ, limit, taskID)
}

// projectExecQueueTick 事件驱动补位：按排队顺序放行，直到项目满额或队列空。
// 取消、归档或已非 pending 的排队行直接清掉，不堵队。放行后立即唤醒对应执行。
func (s *Service) projectExecQueueTick(ctx context.Context, store *TaskStore, now time.Time) error {
	if err := store.ensureDispatchSchema(ctx); err != nil {
		return err
	}
	cutover, err := projectExecTablePresent(ctx, store.db, "project_task_routes")
	if err != nil || !cutover {
		return err
	}
	rows, err := store.db.QueryContext(ctx, `
SELECT project_id, task_id FROM project_exec_queue WHERE root_id=? ORDER BY queued_at ASC, rowid ASC`,
		store.root.ID)
	if err != nil {
		return err
	}
	type queuedItem struct{ project, task string }
	var items []queuedItem
	for rows.Next() {
		var it queuedItem
		if err := rows.Scan(&it.project, &it.task); err != nil {
			rows.Close()
			return err
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	stamp := now.UTC().Format(time.RFC3339Nano)
	var errs []error
	for _, it := range items {
		admitted, queuedAt, err := s.projectExecAdmitQueued(ctx, store, it.project, it.task, stamp)
		if err != nil {
			errs = append(errs, fmt.Errorf("project exec queue %s: %w", it.task, err))
			continue
		}
		if !admitted {
			continue
		}
		if err := s.wakeQueuedExecution(ctx, store, it.task); err != nil {
			// 唤醒失败：任务从未真正开始，原路放回 pending 并恢复排队行（保留
			// 原 queued_at），下一拍重试 —— 不让任务挂在 running 空占一格。
			if rerr := s.revertExecAdmission(ctx, store, it.project, it.task, queuedAt); rerr != nil {
				errs = append(errs, fmt.Errorf("project exec revert %s: %w", it.task, rerr))
				continue
			}
			errs = append(errs, fmt.Errorf("project exec wake %s: %w", it.task, err))
		}
	}
	return errors.Join(errs...)
}

// projectExecAdmitQueued 原子地尝试放行一个排队任务：复核任务仍 pending、未归档，
// 且当前受管项目仍与排队行一致 —— 换绑到别的项目或交还任务方即失效，清行不放行，
// 避免在新项目错启或凭空占格。项目仍满额时不放行。放行成功时任务转 running 并清行，
// 返回原 queued_at 供唤醒失败时原样恢复排队。
func (s *Service) projectExecAdmitQueued(ctx context.Context, store *TaskStore, project, taskID, stamp string) (bool, string, error) {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return false, "", err
	}
	defer tx.Rollback()
	var queuedAt string
	err = tx.QueryRowContext(ctx, `SELECT queued_at FROM project_exec_queue WHERE root_id=? AND task_id=?`,
		store.root.ID, taskID).Scan(&queuedAt)
	if errors.Is(err, sql.ErrNoRows) {
		// 并发路径已清行：放行事实已被处理，不重复。
		return false, "", tx.Commit()
	}
	if err != nil {
		return false, "", err
	}
	var status string
	err = tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE root_id=? AND id=? AND archived_at=''`,
		store.root.ID, taskID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		_, _ = tx.ExecContext(ctx, `DELETE FROM project_exec_queue WHERE root_id=? AND task_id=?`, store.root.ID, taskID)
		return false, "", tx.Commit()
	}
	if err != nil {
		return false, "", err
	}
	if status != StatusPending {
		// 已 running（重复事件）、已终态或被取消：清行，不堵队也不重复占格。
		_, _ = tx.ExecContext(ctx, `DELETE FROM project_exec_queue WHERE root_id=? AND task_id=?`, store.root.ID, taskID)
		return false, "", tx.Commit()
	}
	curProject, managed, err := projectExecProjectOf(ctx, tx, store.root.ID, taskID)
	if errors.Is(err, ErrProjectCutoverFrozen) || errors.Is(err, ErrProjectCutoverBindingMismatch) {
		return false, "", tx.Commit()
	}
	if err != nil {
		return false, "", err
	}
	if !managed || curProject != project {
		// 换绑/交还：排队行记录的项目已不是任务当前归属，清行不放行。
		_, _ = tx.ExecContext(ctx, `DELETE FROM project_exec_queue WHERE root_id=? AND task_id=?`, store.root.ID, taskID)
		return false, "", tx.Commit()
	}
	limit, err := projectExecLimitFor(ctx, tx, store.root.ID, project)
	if err != nil {
		return false, "", err
	}
	occ, err := projectExecOccupancy(ctx, tx, store.root.ID, project, taskID)
	if err != nil {
		return false, "", err
	}
	if occ >= limit {
		return false, "", tx.Commit()
	}
	if err := store.applyTaskStatusTx(ctx, tx, taskID, StatusRunning, false, stamp); err != nil {
		return false, "", err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM project_exec_queue WHERE root_id=? AND task_id=?`, store.root.ID, taskID); err != nil {
		return false, "", err
	}
	if err := tx.Commit(); err != nil {
		return false, "", err
	}
	return true, queuedAt, nil
}

// revertExecAdmission 是补位放行的回退：唤醒失败时任务从未真正开始，把状态原路
// 放回 pending 并恢复排队行（保留原 queued_at，不重排、不饿死他人）。直接 SQL 写
// 而不经 UpdateTaskStatus —— 任务没跑过，不该触发释放钩子再补位一次。
func (s *Service) revertExecAdmission(ctx context.Context, store *TaskStore, project, taskID, queuedAt string) error {
	if _, err := store.db.ExecContext(ctx,
		`UPDATE tasks SET status=?, updated_at=? WHERE root_id=? AND id=? AND status=?`,
		StatusPending, time.Now().UTC().Format(time.RFC3339Nano), store.root.ID, taskID, StatusRunning); err != nil {
		return err
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO project_exec_queue (root_id, project_id, task_id, queued_at)
VALUES (?, ?, ?, ?) ON CONFLICT(root_id, project_id, task_id) DO NOTHING`,
		store.root.ID, project, taskID, queuedAt); err != nil {
		return err
	}
	return nil
}

// admitExecSlotForAttempt 是执行收口点的原子占格：所有真实执行入口（driver 单节点、
// 并发批、循环内层、RunNow、恢复、答后接续）都汇到 RunWorkflowNodeAttempt，这里在
// 认领节点前经同一把闸判定。只从 pending 抬升（与 markTaskRuntimeRunning 同规则）；
// 满额时任务已登记排队（幂等保序）并返回 ErrProjectExecLimitReached，调用方据此干净
// 停住 —— 节点行保持 pending，补位拍重新放行后再跑，不会错启或空占。非 pending
// （已在跑、等待、终态）不在此闸内：重复开始不占新格。
func (s *Service) admitExecSlotForAttempt(ctx context.Context, store *TaskStore, taskID string) error {
	if s == nil || store == nil {
		return nil
	}
	task, err := store.GetTask(ctx, strings.TrimSpace(taskID))
	if err != nil {
		return err
	}
	if task.ArchivedAt != "" || task.Status != StatusPending {
		return nil
	}
	if err := store.admitProjectExecution(ctx, task.ID, false, time.Now().UTC()); err != nil {
		return err
	}
	s.broadcastTask(ctx, store, task.ID)
	return nil
}

// wakeQueuedExecution 放行后事件驱动地恢复执行：有 Run 的唤醒 workflow driver，
// 普通任务交给排队的用户留言派发。返回非 nil 表示唤醒没有完成，调用方应回退放行。
func (s *Service) wakeQueuedExecution(ctx context.Context, store *TaskStore, taskID string) error {
	_, wf, err := s.runflowForTask(ctx, store, taskID)
	if err != nil {
		// 无法判定执行形态：回退，避免任务挂在 running 却没人跑（空占）。
		return err
	}
	if !wf {
		// 普通任务：放行即完成状态抬升，执行由排队的留言派发负责。
		return nil
	}
	if err := s.WakeRunflow(ctx, store.root.ID, taskID, "exec_queue"); err != nil {
		return err
	}
	return nil
}
