package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ClaimEvent 是 CAS 领取：只有 status='pending' 的行能变成 claimed。
// 返回 false 表示已被他人领取或已终态；行不存在返回 ErrRouterEventNotFound。
func (s *RouterStore) ClaimEvent(ctx context.Context, eventID, claimerID string) (bool, error) {
	if err := s.ensureRouterEventTable(); err != nil {
		return false, err
	}
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return false, errors.New("router event id required")
	}
	now := time.Now().UTC().Format(routerTimeLayout)
	res, err := s.db.ExecContext(ctx, `
UPDATE router_events SET status = ?, claimed_by = ?, claimed_at = ?, updated_at = ?
WHERE id = ? AND status = ? AND `+routerRootScope+` AND `+routerEventDue,
		RouterEventClaimed, strings.TrimSpace(claimerID), now, now, eventID, RouterEventPending, s.routingRoot, s.routingRoot)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n > 0 {
		return true, nil
	}
	if _, err := s.eventStatus(ctx, eventID); err != nil {
		return false, err
	}
	return false, nil
}

// CompleteEvent 把 claimed 行推进到终态。只有 done|failed|skipped 是合法目标；
// done 必须由调用方在副作用成功之后调用（先推进游标后丢副作用会变成 failed）。
func (s *RouterStore) CompleteEvent(ctx context.Context, eventID, status, errText string) error {
	if err := s.ensureRouterEventTable(); err != nil {
		return err
	}
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return errors.New("router event id required")
	}
	status = strings.TrimSpace(status)
	switch status {
	case RouterEventDone, RouterEventFailed, RouterEventSkipped:
	default:
		return fmt.Errorf("router event cannot complete to status %q (want done|failed|skipped)", status)
	}
	now := time.Now().UTC().Format(routerTimeLayout)
	res, err := s.db.ExecContext(ctx, `
UPDATE router_events SET status = ?, last_error = ?, completed_at = ?, updated_at = ?
WHERE id = ? AND status = ?`,
		status, errText, now, now, eventID, RouterEventClaimed)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	current, err := s.eventStatus(ctx, eventID)
	if err != nil {
		return err
	}
	if current == RouterEventPending {
		return fmt.Errorf("router event %s must be claimed before completing (status %q)", eventID, current)
	}
	return fmt.Errorf("router event %s already %s", eventID, current)
}

// RetryEvent 把领取中的事件交回队列：status 回 pending、attempt+1、清掉租约。
// 只用于可重试的瞬时失败（模型回合超时/流中断）；返回 false 表示行已不在
// claimed 状态（别的消费者已经收尾），调用方不得再动它。
func (s *RouterStore) RetryEvent(ctx context.Context, eventID, reason string) (bool, error) {
	if err := s.ensureRouterEventTable(); err != nil {
		return false, err
	}
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return false, errors.New("router event id required")
	}
	now := time.Now().UTC().Format(routerTimeLayout)
	res, err := s.db.ExecContext(ctx, `
UPDATE router_events
SET status = ?, attempt = attempt + 1, claimed_by = '', claimed_at = '', last_error = ?, updated_at = ?
WHERE id = ? AND status = ?`,
		RouterEventPending, reason, now, eventID, RouterEventClaimed)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// Apply before LIMIT and again on claim so future appointments cannot starve ready work.
const settlementDeferred = "settlement budget deferred"

// Filter before LIMIT and on claim, including after restart. Budget waits do not
// count as failed attempts and leave the original event payload intact.
const routerEventDue = `CASE
 WHEN kind='scheduled_check' THEN json_extract(payload_json,'$.due') <= unixepoch()
 WHEN kind='turn_settled' AND last_error='` + settlementDeferred + `' THEN unixepoch(updated_at)+60 <= unixepoch()
 ELSE 1 END`

func (s *RouterStore) deferSettlement(ctx context.Context, id, owner string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE router_events SET status=?, claimed_by='', claimed_at='', last_error=?, updated_at=?
 WHERE id=? AND status=? AND claimed_by=? AND kind=?`, RouterEventPending, settlementDeferred, formatRouterTime(time.Now().UTC()), id, RouterEventClaimed, strings.TrimSpace(owner), RouterEventTurnSettled)
	return err
}

// ListPendingEvents 按 created_at, id 稳定返回待处理事件。
func (s *RouterStore) ListPendingEvents(ctx context.Context, limit int) ([]RouterEvent, error) {
	if err := s.ensureRouterEventTable(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+routerEventColumns+`
FROM router_events WHERE status = ? AND `+routerEventDue+` ORDER BY created_at ASC, id ASC LIMIT ?`,
		RouterEventPending, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRouterEvents(rows)
}

// ListEventsByTask 返回一个任务的全部事件（按写入时间正序），供诊断与测试。
func (s *RouterStore) ListEventsByTask(ctx context.Context, taskID string) ([]RouterEvent, error) {
	if err := s.ensureRouterEventTable(); err != nil {
		return nil, err
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, errors.New("task id required")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+routerEventColumns+`
FROM router_events WHERE task_id = ? ORDER BY created_at ASC, id ASC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRouterEvents(rows)
}

// RecoverClaimedEvents 是启动对账：上次进程遗留的 claimed 行恢复为 pending，
// LastError 记录原因（保留原领取者）。done/failed/skipped 绝不复活。
func (s *RouterStore) RecoverClaimedEvents(ctx context.Context, reason string) (int, error) {
	if err := s.ensureRouterEventTable(); err != nil {
		return 0, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "router event claim interrupted"
	}
	now := time.Now().UTC().Format(routerTimeLayout)
	res, err := s.db.ExecContext(ctx, `
UPDATE router_events
SET status = ?,
    last_error = CASE WHEN claimed_by <> '' THEN ? || ' (claimed by ' || claimed_by || ')' ELSE ? END,
    claimed_by = '',
    claimed_at = '',
    updated_at = ?
WHERE status = ? AND `+routerRootScope,
		RouterEventPending, reason, reason, now, RouterEventClaimed, s.routingRoot, s.routingRoot)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// ReclaimStaleEvents 是领取租约的兜底：claimed 行的 claimed_at 早于 before 就
// 打回 pending，LastError 记录原因与原领取者。与 RecoverClaimedEvents 的区别是
// 时间条件 —— 那个只在启动跑一次（进程还活着就永远等不到），这个可以每拍跑。
//
// 判据是 claimed_at 不是 created_at：排队很久但刚被领走的事件是活的。
// done/failed/skipped 绝不复活。
func (s *RouterStore) ReclaimStaleEvents(ctx context.Context, before time.Time, reason string) (int, error) {
	return s.reclaimScopedEvents(ctx, before, reason, "")
}

func (s *RouterStore) reclaimScopedEvents(ctx context.Context, before time.Time, reason, filter string) (int, error) {
	if err := s.ensureRouterEventTable(); err != nil {
		return 0, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "router event lease expired"
	}
	now := time.Now().UTC().Format(routerTimeLayout)
	res, err := s.db.ExecContext(ctx, `
UPDATE router_events
SET status = ?,
    last_error = CASE WHEN claimed_by <> '' THEN ? || ' (claimed by ' || claimed_by || ')' ELSE ? END,
    claimed_by = '',
    claimed_at = '',
    updated_at = ?
WHERE status = ? AND claimed_at <> '' AND claimed_at < ? AND `+routerRootScope+filter,
		RouterEventPending, reason, reason, now, RouterEventClaimed, before.UTC().Format(routerTimeLayout), s.routingRoot, s.routingRoot)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// PruneEvents 回收已终态且早于 cutoff 的行，单次最多 limit 行。
//
// 账本是 append-only 的，但「append-only」说的是不覆写，不是永不回收：每个 Run
// 结算都落一行，节点跑上一年这张表就无限长，而没有任何东西读它（诊断只看最近的）。
//
// 只删 done|failed|skipped。pending/claimed 是还没办完的事，再老也得留着 ——
// 删掉它们等于静默丢事件。分批（子查询取 id + LIMIT）是为了不长事务扫表：
// 一次删不完下一拍接着删，不依赖 SQLITE_ENABLE_UPDATE_DELETE_LIMIT 编译选项。
func (s *RouterStore) PruneEvents(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	if err := s.ensureRouterEventTable(); err != nil {
		return 0, err
	}
	if limit <= 0 {
		limit = routerEventPruneLimit
	}
	// 与 scanRouterEventSourcesBounded 同一口径：created_at 是 RFC3339Nano，
	// 小数位长度不定，直接字符串比较会把 '...:00.5Z' 排到 '...:00Z' 前面。
	// 截到整秒再比，代价是保留边界有 1 秒粒度，对按天计的保留期无所谓。
	cut := cutoff.UTC().Format(routerCoordinateSQLTimeLayout)
	res, err := s.db.ExecContext(ctx, `
DELETE FROM router_events
WHERE id IN (
  SELECT id FROM router_events
  WHERE status IN (?, ?, ?) AND substr(created_at, 1, 19) < ? AND `+routerRootScope+`
  ORDER BY created_at ASC, id ASC
  LIMIT ?
)`, RouterEventDone, RouterEventFailed, RouterEventSkipped, cut, s.routingRoot, s.routingRoot, limit)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// ---- 4a persistent wait wakeup lifecycle ----
// The wakeup ledger follows the same rules as router_events: CAS claim from
// pending, completion only from claimed, due filtering before LIMIT, lease
// recovery/reclaim, retry returning to pending, and terminal-only pruning.
// Unlike router events it uses ProjectWaitStore's injectable clock so tests can
// exercise due, lease and retention boundaries deterministically.

func (p *ProjectWaitStore) ListPendingWakeups(ctx context.Context, now time.Time, limit int) ([]ProjectWaitWakeup, error) {
	if err := p.ensure(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	if now.IsZero() {
		now = p.clockNow()
	}
	rows, err := p.db.QueryContext(ctx, `SELECT `+projectWaitWakeupColumns+`
FROM project_wait_wakeups WHERE status = ? AND due_at <= ?
ORDER BY created_at ASC, wakeup_id ASC LIMIT ?`,
		string(ProjectWaitWakeupPending), formatProjectWaitTime(now), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanProjectWaitWakeupRows(rows)
}

func (p *ProjectWaitStore) ClaimWakeup(ctx context.Context, wakeupID, claimerID string) (bool, error) {
	if err := p.ensure(); err != nil {
		return false, err
	}
	wakeupID = strings.TrimSpace(wakeupID)
	if wakeupID == "" {
		return false, projectWaitInvalid("wakeup id required")
	}
	now := formatProjectWaitTime(p.clockNow())
	res, err := p.db.ExecContext(ctx, `UPDATE project_wait_wakeups
SET status = ?, claimed_by = ?, claimed_at = ?, updated_at = ?
WHERE wakeup_id = ? AND status = ? AND due_at <= ?`,
		string(ProjectWaitWakeupClaimed), strings.TrimSpace(claimerID), now, now,
		wakeupID, string(ProjectWaitWakeupPending), now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n > 0 {
		return true, nil
	}
	if _, err := p.GetWakeup(ctx, wakeupID); err != nil {
		return false, err
	}
	return false, nil
}

func (p *ProjectWaitStore) CompleteWakeup(ctx context.Context, wakeupID string, status ProjectWaitWakeupStatus, errText string) error {
	if err := p.ensure(); err != nil {
		return err
	}
	wakeupID = strings.TrimSpace(wakeupID)
	if wakeupID == "" {
		return projectWaitInvalid("wakeup id required")
	}
	status = ProjectWaitWakeupStatus(strings.TrimSpace(string(status)))
	switch status {
	case ProjectWaitWakeupDone, ProjectWaitWakeupFailed, ProjectWaitWakeupCancelled:
	default:
		return fmt.Errorf("project wait: wakeup cannot complete to status %q (want done|failed|cancelled)", status)
	}
	now := formatProjectWaitTime(p.clockNow())
	res, err := p.db.ExecContext(ctx, `UPDATE project_wait_wakeups
SET status = ?, last_error = ?, completed_at = ?, updated_at = ?
WHERE wakeup_id = ? AND status = ?`,
		string(status), errText, now, now, wakeupID, string(ProjectWaitWakeupClaimed))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	wakeup, err := p.GetWakeup(ctx, wakeupID)
	if err != nil {
		return err
	}
	if wakeup.Status == ProjectWaitWakeupPending {
		return fmt.Errorf("project wait: wakeup %s must be claimed before completing (status %q)", wakeupID, wakeup.Status)
	}
	return fmt.Errorf("project wait: wakeup %s already %s", wakeupID, wakeup.Status)
}

func (p *ProjectWaitStore) RetryWakeup(ctx context.Context, wakeupID, reason string) (bool, error) {
	if err := p.ensure(); err != nil {
		return false, err
	}
	wakeupID = strings.TrimSpace(wakeupID)
	if wakeupID == "" {
		return false, projectWaitInvalid("wakeup id required")
	}
	now := formatProjectWaitTime(p.clockNow())
	res, err := p.db.ExecContext(ctx, `UPDATE project_wait_wakeups
SET status = ?, attempts = attempts + 1, claimed_by = '', claimed_at = '', last_error = ?, updated_at = ?
WHERE wakeup_id = ? AND status = ?`,
		string(ProjectWaitWakeupPending), reason, now, wakeupID, string(ProjectWaitWakeupClaimed))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (p *ProjectWaitStore) RecoverClaimedWakeups(ctx context.Context, reason string) (int, error) {
	if err := p.ensure(); err != nil {
		return 0, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "project wait wakeup claim interrupted"
	}
	now := formatProjectWaitTime(p.clockNow())
	res, err := p.db.ExecContext(ctx, `UPDATE project_wait_wakeups
SET status = ?,
    last_error = CASE WHEN claimed_by <> '' THEN ? || ' (claimed by ' || claimed_by || ')' ELSE ? END,
    claimed_by = '', claimed_at = '', updated_at = ?
WHERE status = ?`,
		string(ProjectWaitWakeupPending), reason, reason, now, string(ProjectWaitWakeupClaimed))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

func (p *ProjectWaitStore) ReclaimStaleWakeups(ctx context.Context, before time.Time, reason string) (int, error) {
	if err := p.ensure(); err != nil {
		return 0, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "project wait wakeup lease expired"
	}
	now := formatProjectWaitTime(p.clockNow())
	res, err := p.db.ExecContext(ctx, `UPDATE project_wait_wakeups
SET status = ?,
    last_error = CASE WHEN claimed_by <> '' THEN ? || ' (claimed by ' || claimed_by || ')' ELSE ? END,
    claimed_by = '', claimed_at = '', updated_at = ?
WHERE status = ? AND claimed_at <> '' AND claimed_at < ?`,
		string(ProjectWaitWakeupPending), reason, reason, now,
		string(ProjectWaitWakeupClaimed), formatProjectWaitTime(before))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

func (p *ProjectWaitStore) PruneWakeups(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	if err := p.ensure(); err != nil {
		return 0, err
	}
	if limit <= 0 {
		limit = 200
	}
	res, err := p.db.ExecContext(ctx, `DELETE FROM project_wait_wakeups
WHERE wakeup_id IN (
  SELECT wakeup_id FROM project_wait_wakeups
  WHERE status IN (?, ?, ?) AND created_at < ?
  ORDER BY created_at ASC, wakeup_id ASC LIMIT ?
)`, string(ProjectWaitWakeupDone), string(ProjectWaitWakeupFailed),
		string(ProjectWaitWakeupCancelled), formatProjectWaitTime(cutoff), limit)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}
