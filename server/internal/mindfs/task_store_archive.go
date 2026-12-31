package mindfs

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// 看板任务归档（#86）：终态任务可以由用户归档 —— 只是任务自己的一个标记，
// 卡片从工作台隐藏、留在看板「已结束 → 归档」子组。自动归档已停用（生产不启动
// StartArchiveSweeper），归档只能由用户经 CLI/UI 显式触发。
//
// 级联语义（用户裁定 A）：归档任务会**给相关会话打归档标记**，但绝不删除
// 后代会话或 JSONL。已有的 usecase.ArchiveSession 是破坏性的（先删子树再标记
// 自己），所以任务归档必须走另一条只标记的路径，见 SessionArchiver。
const (
	// TaskArchiveAfter 是旧自动归档阈值；生产已停用自动扫描，仅保留给历史
	// helper/回归测试，手工归档不依赖它。
	TaskArchiveAfter = 7 * 24 * time.Hour
	// taskArchiveSweepLimit 限制单次扫描归档的行数：一次扫光几千行会让一个
	// 后台拍点里塞进成千上万次 UPDATE + 会话标记，宁可分多次拍点慢慢来。
	taskArchiveSweepLimit = 200
	// taskArchiveSweepInterval 是旧扫描周期；StartArchiveSweeper 生产不接入。
	taskArchiveSweepInterval = time.Hour
)

// ErrTaskNotArchivable 表示只有已完成/取消的任务能归档。
// 在跑、等用户、暂停的任务归档会把它从工作台里藏起来，但它的 Run 还在动 ——
// 那正是「看不见却还在跑」的事故形状，所以直接拒绝。
var ErrTaskNotArchivable = errors.New("only finished tasks can be archived")

// SetTaskArchived 归档时同步释放空闲项目等待，不碰任务 updated_at。
//
// 为什么不动 updated_at：它是看板排序键。归档是「收起来」而不是「这条任务又动了」，
// 改它会让卡片在被归档的瞬间跳到列表最前，也会干扰依赖 updated_at 的增量同步水位。
//
// 幂等：已归档再归档保留首次的归档时间；未归档再取消归档是空操作。
//
// 取消归档会留一个 archive_dismissed_at：旧自动归档扫描曾靠它避免把刚放回的卡
// 再次收走（自动扫描现已停用，字段保留作历史兼容）；时间戳仍刻意不动。
func (s *TaskStore) SetTaskArchived(ctx context.Context, taskID string, archived bool) (Task, error) {
	task, err := s.GetTask(ctx, taskID)
	if err != nil {
		return Task{}, err
	}
	if archived {
		if task.Status != StatusSuccess && task.Status != StatusCancelled {
			return Task{}, ErrTaskNotArchivable
		}
		if task.ArchivedAt != "" {
			return task, nil
		}
		now := s.nowTime().UTC()
		stamp := now.Format(time.RFC3339Nano)
		// 显式归档同时清掉「别再自动收我」的留痕：用户重新归档了，语义回到状态本身。
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return Task{}, err
		}
		defer tx.Rollback()
		res, err := tx.ExecContext(ctx, `UPDATE tasks SET archived_at = ?, archive_dismissed_at = '' WHERE id = ? AND status IN (?, ?) AND archived_at = ''`, stamp, task.ID, StatusSuccess, StatusCancelled)
		if err != nil {
			return Task{}, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return Task{}, err
		} else if n == 0 {
			return Task{}, ErrTaskNotArchivable
		}
		if err := cancelArchivedProjectWaits(ctx, tx, task.RootID, task.ID, formatProjectWaitTime(now)); err != nil {
			return Task{}, err
		}
		task.ArchivedAt = stamp
		// 归档刻意不动 updated_at、也不经过状态机，不留事件的话事后无法追「这张卡
		// 什么时候被收走的」。只在标记真翻转时记，幂等调用不刷屏。
		if err = insertTaskEvent(ctx, tx, TaskEvent{
			ID: newID("event"), TaskID: task.ID, Type: "archived",
			Payload: eventPayload(map[string]any{"archived_at": stamp}), CreatedAt: s.nowTime().UTC(),
		}); err != nil {
			return Task{}, err
		}
		if e, ok := ctx.Value(projectEffectKey{}).(projectEffect); ok {
			if err = recordProjectEffect(ctx, tx, task.ID, e.run, "archive_task"); err != nil {
				return Task{}, err
			}
			if err = recordProjectDelivery(ctx, tx, task, e); err != nil {
				return Task{}, err
			}
		}
		return task, tx.Commit()
	}
	if task.ArchivedAt == "" {
		return task, nil
	}
	dismissed := s.nowUTC()
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET archived_at = '', archive_dismissed_at = ? WHERE id = ?`, dismissed, task.ID); err != nil {
		return Task{}, err
	}
	task.ArchivedAt = ""
	_ = s.AddEvent(ctx, TaskEvent{
		ID: newID("event"), TaskID: task.ID, Type: "unarchived",
		Payload: eventPayload(map[string]any{"archive_dismissed_at": dismissed}), CreatedAt: s.nowTime().UTC(),
	})
	return task, nil
}

// 等待表按需创建。项目订阅把任务记在观察条件上，已触发的等待及唤醒由原回执结算。
func cancelArchivedProjectWaits(ctx context.Context, tx *sql.Tx, root, task, stamp string) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master
 WHERE type='table' AND name='project_waits')`).Scan(&exists); err != nil || !exists {
		return err
	}
	const idle = `SELECT w.wait_id FROM project_waits w
 JOIN project_wait_conditions c ON c.wait_id=w.wait_id
 WHERE w.root_id=? AND w.task_id='' AND w.status='waiting'
 AND w.owner_ref GLOB 'project-task-wake:?*'
 AND CASE WHEN json_valid(w.target_json) THEN json_extract(w.target_json,'$.kind')='project_task_wake' ELSE 0 END
 AND c.condition_id='change' AND c.source_kind='task_change' AND c.source_id=?
 AND NOT EXISTS (SELECT 1 FROM project_wait_conditions other WHERE other.wait_id=w.wait_id AND other.condition_id<>'change')
 AND NOT EXISTS (SELECT 1 FROM project_wait_wakeups q WHERE q.wait_id=w.wait_id)`
	if _, err := tx.ExecContext(ctx, `UPDATE project_wait_conditions SET status='cancelled',updated_at=?
 WHERE status='pending' AND condition_id='change' AND wait_id IN (`+idle+`)`, stamp, root, task); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE project_waits
 SET status='cancelled',trigger_reason='task inactive',updated_at=?,settled_at=?
 WHERE wait_id IN (`+idle+`)`, stamp, stamp, root, task)
	return err
}

func (s *TaskStore) nowUTC() string {
	return s.nowTime().UTC().Format(time.RFC3339Nano)
}

// nowTime 是 store 的时钟（测试用它把「7 天前」变成可控输入）。
func (s *TaskStore) nowTime() time.Time {
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	return now()
}

// ListTasksDueForArchive 返回可直接自动归档的终态任务（旧自动归档扫描 helper；
// 生产自动扫描已停用，保留给既有回归测试）。
//
// 起算点按用户的裁定：#7 —— 用 completed_at，空则回退 updated_at。取消/失败
// 的任务 completed_at 本来就是空，回退是常态而不是异常。已经归档的不再返回；
// 用户手动取消过归档的（archive_dismissed_at 非空）也不再返回 —— 那是明确取舍，
// 不能每小时被同一个判断推翻一次。
func (s *TaskStore) ListTasksDueForArchive(ctx context.Context, cutoff time.Time, limit int) ([]Task, error) {
	if limit <= 0 || limit > taskArchiveSweepLimit {
		limit = taskArchiveSweepLimit
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+taskSelectColumns+` FROM tasks
		  WHERE root_id = ?
		    AND archived_at = ''
		    AND archive_dismissed_at = ''
		    AND status IN (?, ?)
		    AND COALESCE(NULLIF(completed_at, ''), updated_at) < ?
		  ORDER BY updated_at ASC
		  LIMIT ?`,
		strings.TrimSpace(s.root.ID),
		StatusSuccess, StatusCancelled,
		cutoff.UTC().Format(time.RFC3339Nano), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Task{}
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, task)
	}
	return items, rows.Err()
}

// TaskRelatedSessionKeys 汇总「属于这个任务」的会话 key：任务主会话、工作流
// 节点会话、活动上绑定的会话，以及 Router 的后台调度会话。
//
// 只做汇总，不判断存在与否 —— 会话可能早就被删了，归档方按 key 逐个尝试、
// 找不到就跳过（见 api 层的 SessionArchiver 适配器）。
func (s *TaskStore) TaskRelatedSessionKeys(ctx context.Context, taskID string) ([]string, error) {
	keys, err := s.TaskRuntimeSessionKeys(ctx, taskID)
	if err != nil {
		return nil, err
	}
	taskID = strings.TrimSpace(taskID)
	seen := map[string]bool{}
	for _, key := range keys {
		seen[key] = true
	}
	// Router 会话在 router_sessions 里按 (scope, owner_id) 记录；任务范围是
	// 任务归档时唯一会命中的那一类。表一定存在（migrateRouterTables 建过）。
	// Router 会话不进 TaskRuntimeSessionKeys：它是调度者，自己回合跑起来不代表
	// 任务在干活，判「任务是否运行中」时不能把它算成活会话。
	rows, err := s.db.QueryContext(ctx,
		`SELECT session_key FROM router_sessions WHERE scope = ? AND owner_id = ? AND session_key != ''`,
		RouterScopeTask, taskID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return nil, err
		}
		key = strings.TrimSpace(key)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return keys, nil
}

// TaskRuntimeSessionKeys 是任务自己的执行会话：主会话、Run 共享会话与节点会话
// 绑定。归档/删除要用全集（TaskRelatedSessionKeys 在此之上再加 Router 会话），
// 判「任务是否在跑」只认这一份。活动流已退役，不再从对话行反查会话。
func (s *TaskStore) TaskRuntimeSessionKeys(ctx context.Context, taskID string) ([]string, error) {
	taskID = strings.TrimSpace(taskID)
	keys := []string{}
	seen := map[string]bool{}
	add := func(key string) {
		key = strings.TrimSpace(key)
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		keys = append(keys, key)
	}
	var mainKey string
	if err := s.db.QueryRowContext(ctx, `SELECT main_session_key FROM tasks WHERE id = ?`, taskID).Scan(&mainKey); err != nil {
		return nil, err
	}
	add(mainKey)
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT nr.session_key FROM runflow_nodes nr
		   JOIN runflows r ON r.id = nr.run_id
		  WHERE r.task_id = ? AND nr.session_key != ''`, taskID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return nil, err
		}
		add(key)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// session_strategy=run（2026-11-20 起的默认）：一轮 Run 的共享会话只记
	// 在 runflows.session_key 上，节点行反查不到，必须单独收一遍。
	rows, err = s.db.QueryContext(ctx,
		`SELECT DISTINCT session_key FROM runflows WHERE task_id = ? AND session_key != ''`, taskID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return nil, err
		}
		add(key)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return keys, nil
}
