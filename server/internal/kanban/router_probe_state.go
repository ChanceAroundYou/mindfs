package kanban

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"time"
)

// 只读核查的持久化退避状态。
//
// 巡检/停机扫描是 Router 自己的观察，不是任务或 Run 的权威状态，所以单独落在
// router_probe_state：权威表只由既有写路径推进，扫描仍保持只读。状态写进库而不是
// 放内存，进程重启后下一次核查时间与已用退避都保留，不会每 30 秒重新报一遍。
//
// 语义：
//   - 没有行 = 这个现场还没投影过，允许立即核查/投影；
//   - next_check_at 未到 = 同一中断还在退避窗口内，扫描直接跳过；
//   - 到点后每核查一次 attempts+1，间隔按 5m → 10m → 20m ... 翻倍，封顶 6h；
//   - 现场解除（会话恢复、任务/回复终态）时删行，下次中断重新从基础间隔开始。
const (
	routerProbeBaseInterval = 5 * time.Minute
	routerProbeMaxInterval  = 6 * time.Hour
	// routerProbePerTickLimit 给「未知 Run 只读核查」一拍的资源上限；巡检与直连
	// 扫描本身已有各自的 limit。
	routerProbePerTickLimit = 16
	// routerProbeKindUnknownNode 是「启动对账留下的 unknown 节点」的只读核查类型。
	routerProbeKindUnknownNode = "unknown_node"
)

type routerProbeState struct {
	RootID      string
	ProbeKey    string
	TaskID      string
	Kind        string
	TargetRef   string
	Attempts    int
	NextCheckAt time.Time
	LastProbeAt time.Time
}

func routerProbeKeyDirect(activityID string) string {
	return "direct:" + strings.TrimSpace(activityID)
}

func routerProbeKeyHealth(kind RouterEventKind, ref string) string {
	return "health:" + string(kind) + ":" + strings.TrimSpace(ref)
}

func routerProbeKeyUnknownNode(runflowNodeID string) string {
	return "unknown-run:" + strings.TrimSpace(runflowNodeID)
}

// routerProbeBackoff 返回第 attempts 次核查之后到下一次核查的间隔。attempts<=0
// 按基础间隔算；翻倍到封顶后不再增长，保证不设固定失败次数停止门。
func routerProbeBackoff(attempts int) time.Duration {
	d := routerProbeBaseInterval
	for i := 1; i < attempts && d < routerProbeMaxInterval; i++ {
		d *= 2
	}
	if d > routerProbeMaxInterval {
		d = routerProbeMaxInterval
	}
	return d
}

var (
	routerProbeMigrateMu sync.Mutex
	routerProbeMigrated  = map[*sql.DB]struct{}{}
)

func (s *RouterStore) ensureRouterProbeState(ctx context.Context) error {
	if s == nil || s.db == nil {
		return errors.New("router store requires a database")
	}
	routerProbeMigrateMu.Lock()
	_, done := routerProbeMigrated[s.db]
	routerProbeMigrateMu.Unlock()
	if done {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS router_probe_state (
		root_id TEXT NOT NULL,
		probe_key TEXT NOT NULL,
		task_id TEXT NOT NULL DEFAULT '',
		kind TEXT NOT NULL DEFAULT '',
		target_ref TEXT NOT NULL DEFAULT '',
		attempts INTEGER NOT NULL DEFAULT 0,
		next_check_at TEXT NOT NULL,
		last_probe_at TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL,
		PRIMARY KEY (root_id, probe_key)
	)`)
	if err != nil {
		return err
	}
	routerProbeMigrateMu.Lock()
	routerProbeMigrated[s.db] = struct{}{}
	routerProbeMigrateMu.Unlock()
	return nil
}

// routerProbeDue 读该现场的下一次核查时间；没有行时视为「可立即核查」。
func (s *RouterStore) routerProbeDue(ctx context.Context, rootID, probeKey string, now time.Time) (routerProbeState, bool, error) {
	rootID = strings.TrimSpace(rootID)
	probeKey = strings.TrimSpace(probeKey)
	if rootID == "" || probeKey == "" {
		return routerProbeState{}, false, errors.New("router probe requires root id and probe key")
	}
	if err := s.ensureRouterProbeState(ctx); err != nil {
		return routerProbeState{}, false, err
	}
	var (
		st                     routerProbeState
		next, last, updatedRaw string
	)
	err := s.db.QueryRowContext(ctx, `SELECT root_id, probe_key, task_id, kind, target_ref, attempts, next_check_at, last_probe_at, updated_at
		FROM router_probe_state WHERE root_id=? AND probe_key=?`, rootID, probeKey).
		Scan(&st.RootID, &st.ProbeKey, &st.TaskID, &st.Kind, &st.TargetRef, &st.Attempts, &next, &last, &updatedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return routerProbeState{RootID: rootID, ProbeKey: probeKey}, true, nil
	}
	if err != nil {
		return routerProbeState{}, false, err
	}
	st.NextCheckAt = parseRouterProbeTime(next)
	st.LastProbeAt = parseRouterProbeTime(last)
	due := st.NextCheckAt.IsZero() || !now.UTC().Before(st.NextCheckAt.UTC())
	return st, due, nil
}

// recordRouterProbe 记一次已发生的核查/投影：attempts+1，下次核查时间按新
// attempts 的退避间隔顺延。只写 Router 自己的观察表。
func (s *RouterStore) recordRouterProbe(ctx context.Context, st routerProbeState, now time.Time) error {
	st.RootID = strings.TrimSpace(st.RootID)
	st.ProbeKey = strings.TrimSpace(st.ProbeKey)
	if st.RootID == "" || st.ProbeKey == "" {
		return errors.New("router probe requires root id and probe key")
	}
	if err := s.ensureRouterProbeState(ctx); err != nil {
		return err
	}
	st.Attempts++
	now = now.UTC()
	next := now.Add(routerProbeBackoff(st.Attempts))
	_, err := s.db.ExecContext(ctx, `INSERT INTO router_probe_state
		(root_id, probe_key, task_id, kind, target_ref, attempts, next_check_at, last_probe_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?)
		ON CONFLICT(root_id, probe_key) DO UPDATE SET
			task_id=excluded.task_id,
			kind=excluded.kind,
			target_ref=excluded.target_ref,
			attempts=excluded.attempts,
			next_check_at=excluded.next_check_at,
			last_probe_at=excluded.last_probe_at,
			updated_at=excluded.updated_at`,
		st.RootID, st.ProbeKey, st.TaskID, st.Kind, st.TargetRef, st.Attempts,
		next.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	return err
}

func (s *RouterStore) clearRouterProbe(ctx context.Context, rootID, probeKey string) error {
	if err := s.ensureRouterProbeState(ctx); err != nil {
		return err
	}
	rootID = strings.TrimSpace(rootID)
	probeKey = strings.TrimSpace(probeKey)
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM router_probe_state WHERE root_id=? AND probe_key=? LIMIT 1`, rootID, probeKey).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM router_probe_state WHERE root_id=? AND probe_key=?`, rootID, probeKey)
	return err
}

// clearRouterHealthProbesForTask 在任务被判定健康/终态时清掉它的巡检退避。只删
// health: 前缀，避免误清同一任务里仍停着的直连回复的退避。先 SELECT 再 DELETE，
// 健康任务占多数时不要每拍都去抢 SQLite 写锁。
func (s *RouterStore) clearRouterHealthProbesForTask(ctx context.Context, rootID, taskID string) error {
	if err := s.ensureRouterProbeState(ctx); err != nil {
		return err
	}
	rootID = strings.TrimSpace(rootID)
	taskID = strings.TrimSpace(taskID)
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM router_probe_state
		WHERE root_id=? AND task_id=? AND probe_key LIKE 'health:%' LIMIT 1`, rootID, taskID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM router_probe_state
		WHERE root_id=? AND task_id=? AND probe_key LIKE 'health:%'`, rootID, taskID)
	return err
}

func (s *RouterStore) listRouterProbes(ctx context.Context, rootID, prefix string, limit int) ([]routerProbeState, error) {
	if err := s.ensureRouterProbeState(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = routerProbePerTickLimit
	}
	rows, err := s.db.QueryContext(ctx, `SELECT root_id, probe_key, task_id, kind, target_ref, attempts, next_check_at, last_probe_at
		FROM router_probe_state WHERE root_id=? AND probe_key LIKE ? ORDER BY next_check_at LIMIT ?`,
		strings.TrimSpace(rootID), strings.TrimSpace(prefix)+"%", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []routerProbeState
	for rows.Next() {
		var (
			st         routerProbeState
			next, last string
		)
		if err := rows.Scan(&st.RootID, &st.ProbeKey, &st.TaskID, &st.Kind, &st.TargetRef, &st.Attempts, &next, &last); err != nil {
			return nil, err
		}
		st.NextCheckAt = parseRouterProbeTime(next)
		st.LastProbeAt = parseRouterProbeTime(last)
		out = append(out, st)
	}
	return out, rows.Err()
}

func parseRouterProbeTime(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

// routerProbeDirectActivityID 从 direct:<id> 键里取回复 ID。
func routerProbeDirectActivityID(probeKey string) string {
	id, ok := strings.CutPrefix(probeKey, "direct:")
	if !ok {
		return ""
	}
	return strings.TrimSpace(id)
}
