package kanban

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"time"
)

// 监管预算暂停的持久化记录。
//
// 与 T1 的 router_probe_state 刻意分表，语义不混：
//   - router_probe_state 记录「只读核查还要等多久再观察」，驱动的是**观察**；
//   - router_supervision_budget_pause 记录「写动作被资源预算挡下、任务转入内部
//     暂停」这一事实，驱动的是跨重启的**语义恢复**与同一任务的重复耗尽去重，
//     绝不触发重试，也绝不把重试塞进只读核查。
//
// 预算用尽不是业务决定：它不改变任务授权、不产生 ask/attention、不把任务投影成
// waiting_user。真正重新评估仍走既有的决策/动作校验路径（预算从权威的决策与动作
// 计数重新计算）；这张表只保留「暂停过」这一事实，窗口过去后由复查清掉，因此不构成
// 「预算用尽即永久停止」的固定次数门。

// supervisionBudgetPauseRetention 是暂停记录的保留窗口，与小时额度口径对齐：
// 一个窗口内同一任务不再重复落记录；窗口过去后由复查清掉，允许下一周期重新评估。
const supervisionBudgetPauseRetention = time.Hour

const supervisionBudgetPauseTable = "router_supervision_budget_pause"

// supervisionBudgetPause 一条「任务因监管写动作预算用尽而内部暂停」的持久记录。
type supervisionBudgetPause struct {
	RootID     string
	TaskID     string
	PauseKey   string
	Kind       string
	Reason     string
	RetryAfter time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// supervisionBudgetPauseKey 用任务维度做稳定键：同一任务反复耗尽预算只刷新同一行，
// 不按事件/回合生成新键，从而避免每拍重复落记录。
func supervisionBudgetPauseKey(taskID string) string {
	return "budget:" + strings.TrimSpace(taskID)
}

var (
	supervisionBudgetPauseMigrateMu sync.Mutex
	supervisionBudgetPauseMigrated  = map[*sql.DB]struct{}{}
)

func (s *RouterStore) ensureSupervisionBudgetPauseTable(ctx context.Context) error {
	if s == nil || s.db == nil {
		return errors.New("router store requires a database")
	}
	supervisionBudgetPauseMigrateMu.Lock()
	_, done := supervisionBudgetPauseMigrated[s.db]
	supervisionBudgetPauseMigrateMu.Unlock()
	if done {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+supervisionBudgetPauseTable+` (
		root_id TEXT NOT NULL,
		task_id TEXT NOT NULL DEFAULT '',
		pause_key TEXT NOT NULL,
		kind TEXT NOT NULL DEFAULT '',
		reason TEXT NOT NULL DEFAULT '',
		retry_after TEXT NOT NULL,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		PRIMARY KEY (root_id, pause_key)
	)`)
	if err != nil {
		return err
	}
	supervisionBudgetPauseMigrateMu.Lock()
	supervisionBudgetPauseMigrated[s.db] = struct{}{}
	supervisionBudgetPauseMigrateMu.Unlock()
	return nil
}

// recordSupervisionBudgetPause 幂等落一条暂停事实。重复耗尽只刷新原因/窗口，
// 不会新增行，因此不会每 30s 重复记录。
func (s *RouterStore) recordSupervisionBudgetPause(ctx context.Context, pause supervisionBudgetPause, now time.Time) error {
	if s == nil || s.db == nil {
		return errors.New("record supervision budget pause: store requires a database")
	}
	pause.RootID = strings.TrimSpace(pause.RootID)
	pause.TaskID = strings.TrimSpace(pause.TaskID)
	pause.PauseKey = strings.TrimSpace(pause.PauseKey)
	if pause.PauseKey == "" {
		pause.PauseKey = supervisionBudgetPauseKey(pause.TaskID)
	}
	if pause.RootID == "" || pause.PauseKey == "" {
		return errors.New("record supervision budget pause: root id and pause key required")
	}
	if err := s.ensureSupervisionBudgetPauseTable(ctx); err != nil {
		return err
	}
	now = now.UTC()
	retryAfter := pause.RetryAfter.UTC()
	if pause.RetryAfter.IsZero() {
		retryAfter = now.Add(supervisionBudgetPauseRetention)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO `+supervisionBudgetPauseTable+`
		(root_id, task_id, pause_key, kind, reason, retry_after, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?)
		ON CONFLICT(root_id, pause_key) DO UPDATE SET
			task_id=excluded.task_id,
			kind=excluded.kind,
			reason=excluded.reason,
			retry_after=excluded.retry_after,
			updated_at=excluded.updated_at`,
		pause.RootID, pause.TaskID, pause.PauseKey, pause.Kind, pause.Reason,
		retryAfter.Format(routerTimeLayout), now.Format(routerTimeLayout), now.Format(routerTimeLayout))
	return err
}

// supervisionBudgetPauseActive 报告某任务当前是否处于预算暂停。
func (s *RouterStore) supervisionBudgetPauseActive(ctx context.Context, rootID, pauseKey string) (bool, error) {
	if s == nil || s.db == nil {
		return false, errors.New("supervision budget pause: store requires a database")
	}
	rootID = strings.TrimSpace(rootID)
	pauseKey = strings.TrimSpace(pauseKey)
	if rootID == "" || pauseKey == "" {
		return false, nil
	}
	if err := s.ensureSupervisionBudgetPauseTable(ctx); err != nil {
		return false, err
	}
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM `+supervisionBudgetPauseTable+
		` WHERE root_id=? AND pause_key=? LIMIT 1`, rootID, pauseKey).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *RouterStore) listSupervisionBudgetPauses(ctx context.Context, rootID string) ([]supervisionBudgetPause, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("supervision budget pause: store requires a database")
	}
	rootID = strings.TrimSpace(rootID)
	if rootID == "" {
		return nil, nil
	}
	if err := s.ensureSupervisionBudgetPauseTable(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT root_id, task_id, pause_key, kind, reason, retry_after, created_at, updated_at
		FROM `+supervisionBudgetPauseTable+` WHERE root_id=? ORDER BY retry_after`, rootID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []supervisionBudgetPause
	for rows.Next() {
		var p supervisionBudgetPause
		var retryAfter, createdAt, updatedAt string
		if err := rows.Scan(&p.RootID, &p.TaskID, &p.PauseKey, &p.Kind, &p.Reason, &retryAfter, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		p.RetryAfter = parseRouterTime(retryAfter)
		p.CreatedAt = parseRouterTime(createdAt)
		p.UpdatedAt = parseRouterTime(updatedAt)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *RouterStore) clearSupervisionBudgetPause(ctx context.Context, rootID, pauseKey string) error {
	if s == nil || s.db == nil {
		return errors.New("supervision budget pause: store requires a database")
	}
	rootID = strings.TrimSpace(rootID)
	pauseKey = strings.TrimSpace(pauseKey)
	if rootID == "" || pauseKey == "" {
		return nil
	}
	if err := s.ensureSupervisionBudgetPauseTable(ctx); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM `+supervisionBudgetPauseTable+` WHERE root_id=? AND pause_key=?`, rootID, pauseKey)
	return err
}

// recheckSupervisionBudgetPauses 清掉已过窗口的暂停记录：让暂停事实不永久滞留
// （不设永久停止门），并避免同一任务长期占着过期的行。预算恢复后的「重新评估」
// 仍由既有决策/动作校验在下一个事件上完成，这里不触发任何写动作。
func (s *RouterStore) recheckSupervisionBudgetPauses(ctx context.Context, rootID string, now time.Time) (int, error) {
	pauses, err := s.listSupervisionBudgetPauses(ctx, rootID)
	if err != nil {
		return 0, err
	}
	now = now.UTC()
	cleared := 0
	for _, p := range pauses {
		if p.RetryAfter.IsZero() || p.RetryAfter.After(now) {
			continue
		}
		if err := s.clearSupervisionBudgetPause(ctx, p.RootID, p.PauseKey); err != nil {
			return cleared, err
		}
		cleared++
	}
	return cleared, nil
}
