package kanban

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

type ProjectWaitStore struct {
	db  *sql.DB
	now func() time.Time
}

func NewProjectWaitStore(db *sql.DB) *ProjectWaitStore {
	return &ProjectWaitStore{db: db, now: time.Now}
}

func (s *TaskStore) ProjectWait() *ProjectWaitStore {
	store := NewProjectWaitStore(s.db)
	if s.now != nil {
		store.now = s.now
	}
	return store
}

func (p *ProjectWaitStore) ensure() error {
	return ensureProjectWaitSchema(p.db)
}

const projectWaitColumns = `wait_id, root_id, project_id, session_key, task_id, owner_ref, run_id,
 mode, paused, status, cursor, target_json, trigger_source_kind, trigger_source_id,
 trigger_change_version, trigger_reason, trigger_evidence_json, created_at, updated_at, settled_at`

const projectWaitConditionColumns = `wait_id, condition_id, position, source_kind, source_id,
 run_id, expect, status, seen_version, reason, evidence_json, created_at, updated_at, settled_at`

const projectWaitWakeupColumns = `wakeup_id, wait_id, root_id, project_id, session_key, task_id,
 owner_ref, run_id, target_json, source_kind, source_id, change_version, outcome, reason,
 status, attempts, claimed_by, claimed_at, due_at, last_error, created_at, updated_at, completed_at`

func newProjectWaitID() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("project wait: generate id: %w", err)
	}
	return "wait_" + hex.EncodeToString(raw[:]), nil
}

func (p *ProjectWaitStore) insertWaitTx(ctx context.Context, tx *sql.Tx, reg ProjectWaitRegistration, now time.Time) (bool, error) {
	if reg.WaitID == "" {
		id, err := newProjectWaitID()
		if err != nil {
			return false, err
		}
		reg.WaitID = id
	}
	stamp := formatProjectWaitTime(now)
	res, err := tx.ExecContext(ctx, `INSERT INTO project_waits (`+projectWaitColumns+`) VALUES (
 ?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(wait_id) DO NOTHING`,
		reg.WaitID, reg.RootID, reg.ProjectID, reg.SessionKey, reg.TaskID, reg.OwnerRef, reg.RunID,
		string(reg.Mode), boolInt(reg.Paused), string(ProjectWaitStatusWaiting), reg.Cursor,
		string(reg.Target), "", "", "", "", "", stamp, stamp, "")
	if err != nil {
		return false, fmt.Errorf("project wait: insert wait: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("project wait: insert wait rows: %w", err)
	}
	if n == 0 {
		existing, err := p.loadWait(ctx, tx, reg.WaitID)
		if err != nil {
			return false, err
		}
		if !existing.matchesRegistration(reg) {
			return false, fmt.Errorf("%w: %s", ErrProjectWaitConflict, reg.WaitID)
		}
		return false, nil
	}
	for i, c := range reg.Conditions {
		_, err := tx.ExecContext(ctx, `INSERT INTO project_wait_conditions (`+projectWaitConditionColumns+`) VALUES (
 ?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			reg.WaitID, c.ConditionID, i, string(c.SourceKind), c.SourceID, c.RunID, c.Expect,
			string(ProjectWaitConditionPending), c.SeenVersion, "", "", stamp, stamp, "")
		if err != nil {
			return false, fmt.Errorf("project wait: insert condition %q: %w", c.ConditionID, err)
		}
	}
	return true, nil
}

// 同号重登只能恢复同一份委托。暂停、游标和条件的已见版本随执行变化，
// 重试不能把它们重置到初次登记时的值。
func (w ProjectWait) matchesRegistration(r ProjectWaitRegistration) bool {
	if w.RootID != r.RootID || w.ProjectID != r.ProjectID || w.SessionKey != r.SessionKey ||
		w.TaskID != r.TaskID || w.OwnerRef != r.OwnerRef || w.RunID != r.RunID ||
		w.Mode != r.Mode || string(w.Target) != string(r.Target) || len(w.Conditions) != len(r.Conditions) {
		return false
	}
	for i, want := range r.Conditions {
		c := w.Conditions[i]
		if c.ConditionID != want.ConditionID || c.SourceKind != want.SourceKind ||
			c.SourceID != want.SourceID || c.RunID != want.RunID || c.Expect != want.Expect {
			return false
		}
	}
	return true
}

func (p *ProjectWaitStore) GetWait(ctx context.Context, waitID string) (ProjectWait, error) {
	if err := p.ensure(); err != nil {
		return ProjectWait{}, err
	}
	waitID = strings.TrimSpace(waitID)
	if waitID == "" {
		return ProjectWait{}, projectWaitInvalid("wait id required")
	}
	wait, err := p.loadWait(ctx, p.db, waitID)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectWait{}, fmt.Errorf("%w: %s", ErrProjectWaitNotFound, waitID)
	}
	return wait, err
}

func (p *ProjectWaitStore) loadWait(ctx context.Context, q projectWaitExecer, waitID string) (ProjectWait, error) {
	row := q.QueryRowContext(ctx, `SELECT `+projectWaitColumns+` FROM project_waits WHERE wait_id = ?`, waitID)
	wait, err := scanProjectWait(row.Scan)
	if err != nil {
		return ProjectWait{}, err
	}
	conds, err := loadProjectWaitConditions(ctx, q, waitID)
	if err != nil {
		return ProjectWait{}, err
	}
	wait.Conditions = conds
	return wait, nil
}

func scanProjectWait(scan func(...any) error) (ProjectWait, error) {
	var wait ProjectWait
	var mode, status, paused, target, created, updated, settled string
	var triggerKind string
	if err := scan(&wait.WaitID, &wait.RootID, &wait.ProjectID, &wait.SessionKey, &wait.TaskID,
		&wait.OwnerRef, &wait.RunID, &mode, &paused, &status, &wait.Cursor, &target,
		&triggerKind, &wait.TriggerSourceID, &wait.TriggerChangeVersion, &wait.TriggerReason,
		&wait.TriggerEvidenceJSON, &created, &updated, &settled); err != nil {
		return ProjectWait{}, err
	}
	wait.Mode = ProjectWaitMode(mode)
	wait.Paused = paused == "1" || paused == "true"
	wait.Status = ProjectWaitStatus(status)
	wait.Target = jsonRawOrObject(target)
	wait.TriggerSourceKind = ProjectWaitSourceKind(triggerKind)
	wait.CreatedAt = parseProjectWaitTime(created)
	wait.UpdatedAt = parseProjectWaitTime(updated)
	wait.SettledAt = parseProjectWaitTime(settled)
	return wait, nil
}

func jsonRawOrObject(raw string) []byte {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "{}"
	}
	return []byte(raw)
}

func loadProjectWaitConditions(ctx context.Context, q projectWaitExecer, waitID string) ([]ProjectWaitCondition, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+projectWaitConditionColumns+`
FROM project_wait_conditions WHERE wait_id = ? ORDER BY position ASC, condition_id ASC`, waitID)
	if err != nil {
		return nil, fmt.Errorf("project wait: load conditions: %w", err)
	}
	defer rows.Close()
	var out []ProjectWaitCondition
	for rows.Next() {
		var cond ProjectWaitCondition
		var kind, status, created, updated, settled string
		if err := rows.Scan(&cond.WaitID, &cond.ConditionID, &cond.Position, &kind, &cond.SourceID,
			&cond.RunID, &cond.Expect, &status, &cond.SeenVersion, &cond.Reason,
			&cond.EvidenceJSON, &created, &updated, &settled); err != nil {
			return nil, fmt.Errorf("project wait: scan condition: %w", err)
		}
		cond.SourceKind = ProjectWaitSourceKind(kind)
		cond.Status = ProjectWaitConditionStatus(status)
		cond.CreatedAt = parseProjectWaitTime(created)
		cond.UpdatedAt = parseProjectWaitTime(updated)
		cond.SettledAt = parseProjectWaitTime(settled)
		out = append(out, cond)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (p *ProjectWaitStore) ListConditions(ctx context.Context, waitID string) ([]ProjectWaitCondition, error) {
	if err := p.ensure(); err != nil {
		return nil, err
	}
	waitID = strings.TrimSpace(waitID)
	if waitID == "" {
		return nil, projectWaitInvalid("wait id required")
	}
	return loadProjectWaitConditions(ctx, p.db, waitID)
}

func (p *ProjectWaitStore) ListWaits(ctx context.Context, filter ProjectWaitListFilter) ([]ProjectWait, error) {
	if err := p.ensure(); err != nil {
		return nil, err
	}
	where := []string{"1=1"}
	var args []any
	add := func(clause string, value any) {
		where = append(where, clause)
		args = append(args, value)
	}
	if v := strings.TrimSpace(filter.RootID); v != "" {
		add("root_id = ?", v)
	}
	if v := strings.TrimSpace(filter.SessionKey); v != "" {
		add("session_key = ?", v)
	}
	if v := strings.TrimSpace(filter.TaskID); v != "" {
		add("task_id = ?", v)
	}
	if v := strings.TrimSpace(filter.OwnerRef); v != "" {
		add("owner_ref = ?", v)
	}
	if filter.Status != "" {
		add("status = ?", string(filter.Status))
	}
	rows, err := p.db.QueryContext(ctx, `SELECT `+projectWaitColumns+` FROM project_waits WHERE `+
		strings.Join(where, " AND ")+` ORDER BY created_at ASC, wait_id ASC`, args...)
	if err != nil {
		return nil, fmt.Errorf("project wait: list waits: %w", err)
	}
	var ids []string
	for rows.Next() {
		wait, err := scanProjectWait(rows.Scan)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("project wait: scan wait: %w", err)
		}
		ids = append(ids, wait.WaitID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	out := make([]ProjectWait, 0, len(ids))
	for _, id := range ids {
		wait, err := p.GetWait(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, wait)
	}
	return out, nil
}

func (p *ProjectWaitStore) GetWakeup(ctx context.Context, wakeupID string) (ProjectWaitWakeup, error) {
	if err := p.ensure(); err != nil {
		return ProjectWaitWakeup{}, err
	}
	wakeupID = strings.TrimSpace(wakeupID)
	if wakeupID == "" {
		return ProjectWaitWakeup{}, projectWaitInvalid("wakeup id required")
	}
	wakeup, err := p.loadWakeup(ctx, wakeupID)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectWaitWakeup{}, fmt.Errorf("%w: %s", ErrProjectWaitWakeupNotFound, wakeupID)
	}
	return wakeup, err
}

func (p *ProjectWaitStore) loadWakeup(ctx context.Context, wakeupID string) (ProjectWaitWakeup, error) {
	row := p.db.QueryRowContext(ctx, `SELECT `+projectWaitWakeupColumns+`
FROM project_wait_wakeups WHERE wakeup_id = ?`, wakeupID)
	return scanProjectWaitWakeup(row.Scan)
}

func (p *ProjectWaitStore) ListWakeupsByWait(ctx context.Context, waitID string) ([]ProjectWaitWakeup, error) {
	if err := p.ensure(); err != nil {
		return nil, err
	}
	waitID = strings.TrimSpace(waitID)
	if waitID == "" {
		return nil, projectWaitInvalid("wait id required")
	}
	rows, err := p.db.QueryContext(ctx, `SELECT `+projectWaitWakeupColumns+`
FROM project_wait_wakeups WHERE wait_id = ? ORDER BY created_at ASC, wakeup_id ASC`, waitID)
	if err != nil {
		return nil, fmt.Errorf("project wait: list wakeups: %w", err)
	}
	defer rows.Close()
	return scanProjectWaitWakeupRows(rows)
}

func scanProjectWaitWakeup(scan func(...any) error) (ProjectWaitWakeup, error) {
	var w ProjectWaitWakeup
	var kind, target, outcome, status string
	if err := scan(&w.WakeupID, &w.WaitID, &w.RootID, &w.ProjectID, &w.SessionKey, &w.TaskID,
		&w.OwnerRef, &w.RunID, &target, &kind, &w.SourceID, &w.ChangeVersion, &outcome,
		&w.Reason, &status, &w.Attempts, &w.ClaimedBy, &w.ClaimedAt, &w.DueAt, &w.LastError,
		&w.CreatedAt, &w.UpdatedAt, &w.CompletedAt); err != nil {
		return ProjectWaitWakeup{}, err
	}
	w.Target = jsonRawOrObject(target)
	w.SourceKind = ProjectWaitSourceKind(kind)
	w.Outcome = ProjectWaitStatus(outcome)
	w.Status = ProjectWaitWakeupStatus(status)
	return w, nil
}

func scanProjectWaitWakeupRows(rows *sql.Rows) ([]ProjectWaitWakeup, error) {
	var out []ProjectWaitWakeup
	for rows.Next() {
		w, err := scanProjectWaitWakeup(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("project wait: scan wakeup: %w", err)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// PauseWait 暂停结算与唤醒，但继续记录命中、信号与游标。暂停期间条件满足也
// 保持 waiting；ResumeWait 再按已记录状态结算，不丢已发生的命中。
func (p *ProjectWaitStore) PauseWait(ctx context.Context, waitID string) (ProjectWait, bool, error) {
	return p.updateWaitControl(ctx, waitID, func(tx *sql.Tx, wait *ProjectWait, now time.Time) (bool, error) {
		if wait.Status != ProjectWaitStatusWaiting || wait.Paused {
			return false, nil
		}
		wait.Paused = true
		wait.UpdatedAt = now
		_, err := tx.ExecContext(ctx, `UPDATE project_waits SET paused = 1, updated_at = ? WHERE wait_id = ?`,
			formatProjectWaitTime(now), wait.WaitID)
		return true, err
	})
}

// ResumeWait 解除暂停并立即按已记录的条件状态重算是否结算。
func (p *ProjectWaitStore) ResumeWait(ctx context.Context, waitID string) (ProjectWait, bool, error) {
	return p.updateWaitControl(ctx, waitID, func(tx *sql.Tx, wait *ProjectWait, now time.Time) (bool, error) {
		if wait.Status != ProjectWaitStatusWaiting || !wait.Paused {
			return false, nil
		}
		wait.Paused = false
		wait.UpdatedAt = now
		if _, err := tx.ExecContext(ctx, `UPDATE project_waits SET paused = 0, updated_at = ? WHERE wait_id = ?`,
			formatProjectWaitTime(now), wait.WaitID); err != nil {
			return false, err
		}
		_, err := p.evaluateWaitTx(ctx, tx, wait, nil, now)
		return true, err
	})
}

// CancelWait 取消仍在等待的持久等待。迟到取消（已结算/已取消）不改变结果、
// 不撤销已完成结算；返回 false 表示未改变。
func (p *ProjectWaitStore) CancelWait(ctx context.Context, waitID, reason string) (ProjectWait, bool, error) {
	reason = strings.TrimSpace(reason)
	return p.updateWaitControl(ctx, waitID, func(tx *sql.Tx, wait *ProjectWait, now time.Time) (bool, error) {
		if wait.Status != ProjectWaitStatusWaiting {
			return false, nil
		}
		stamp := formatProjectWaitTime(now)
		wait.Status = ProjectWaitStatusCancelled
		wait.TriggerReason = reason
		wait.UpdatedAt = now
		wait.SettledAt = now
		if _, err := tx.ExecContext(ctx, `UPDATE project_waits
SET status = ?, trigger_reason = ?, updated_at = ?, settled_at = ? WHERE wait_id = ? AND status = ?`,
			string(ProjectWaitStatusCancelled), reason, stamp, stamp, wait.WaitID, string(ProjectWaitStatusWaiting)); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE project_wait_conditions
SET status = ?, updated_at = ? WHERE wait_id = ? AND status = ?`,
			string(ProjectWaitConditionCancelled), stamp, wait.WaitID, string(ProjectWaitConditionPending)); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE project_wait_wakeups
SET status = ?, last_error = ?, updated_at = ?, completed_at = ? WHERE wait_id = ? AND status = ?`,
			string(ProjectWaitWakeupCancelled), reason, stamp, stamp, wait.WaitID, string(ProjectWaitWakeupPending)); err != nil {
			return false, err
		}
		return true, nil
	})
}

func (p *ProjectWaitStore) updateWaitControl(
	ctx context.Context,
	waitID string,
	fn func(tx *sql.Tx, wait *ProjectWait, now time.Time) (bool, error),
) (ProjectWait, bool, error) {
	if err := p.ensure(); err != nil {
		return ProjectWait{}, false, err
	}
	waitID = strings.TrimSpace(waitID)
	if waitID == "" {
		return ProjectWait{}, false, projectWaitInvalid("wait id required")
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectWait{}, false, fmt.Errorf("project wait: begin control: %w", err)
	}
	defer tx.Rollback()
	wait, err := p.loadWait(ctx, tx, waitID)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectWait{}, false, fmt.Errorf("%w: %s", ErrProjectWaitNotFound, waitID)
	}
	if err != nil {
		return ProjectWait{}, false, err
	}
	changed, err := fn(tx, &wait, p.clockNow())
	if err != nil {
		return ProjectWait{}, false, err
	}
	if !changed {
		if err := tx.Commit(); err != nil {
			return ProjectWait{}, false, err
		}
		return wait, false, nil
	}
	updated, err := p.loadWait(ctx, tx, waitID)
	if err != nil {
		return ProjectWait{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return ProjectWait{}, false, fmt.Errorf("project wait: commit control: %w", err)
	}
	return updated, true, nil
}
