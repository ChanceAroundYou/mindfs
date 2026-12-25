package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Project Router 4b 崩溃恢复（G-WTQ，docs/plans/2026-12-23-task-lifecycle.md）。
//
// 一个需要外部副作用的动作按「写 outbox → 认领 → 送达 → 动作」推进，每个环节
// 都以真实副作用查询（Written/Delivered/Acted）为准，数据库只记录已确认的
// 进度。任一环节后崩溃，重开临时库都会跳过已存在副作用、只补缺失环节，并始终
// 沿用原 ActionID 与 ActionNo，动作结果里不出现第二个动作号。

type ProjectResponsibilityState string

const (
	ProjectResponsibilityPending   ProjectResponsibilityState = "pending"
	ProjectResponsibilityCompleted ProjectResponsibilityState = "completed"
)

type ProjectResponsibilityCrashPoint string

const (
	ProjectCrashAfterWrite   ProjectResponsibilityCrashPoint = "after_write"
	ProjectCrashAfterClaim   ProjectResponsibilityCrashPoint = "after_claim"
	ProjectCrashAfterDeliver ProjectResponsibilityCrashPoint = "after_deliver"
	ProjectCrashAfterAction  ProjectResponsibilityCrashPoint = "after_action"
)

var (
	ErrProjectRecoveryCrash    = errors.New("project recovery: simulated crash")
	ErrProjectRecoveryConflict = errors.New("project recovery: action id conflict")
	ErrProjectRecoveryNotFound = errors.New("project recovery: responsibility not found")
	ErrProjectRecoveryInvalid  = errors.New("project recovery: invalid input")
)

type ProjectResponsibilityRecord struct {
	ActionID    string                     `json:"action_id"`
	ActionNo    int64                      `json:"action_no"`
	RootID      string                     `json:"root_id"`
	ProjectID   string                     `json:"project_id,omitempty"`
	SessionKey  string                     `json:"session_key,omitempty"`
	TaskID      string                     `json:"task_id,omitempty"`
	RunID       string                     `json:"run_id,omitempty"`
	Body        string                     `json:"body,omitempty"`
	PayloadJSON string                     `json:"payload_json,omitempty"`
	State       ProjectResponsibilityState `json:"state"`
	ClaimedBy   string                     `json:"claimed_by,omitempty"`
	WrittenAt   time.Time                  `json:"written_at,omitempty"`
	ClaimedAt   time.Time                  `json:"claimed_at,omitempty"`
	DeliveredAt time.Time                  `json:"delivered_at,omitempty"`
	ActedAt     time.Time                  `json:"acted_at,omitempty"`
	CompletedAt time.Time                  `json:"completed_at,omitempty"`
	DueAt       time.Time                  `json:"due_at,omitempty"`
	CreatedAt   time.Time                  `json:"created_at"`
	UpdatedAt   time.Time                  `json:"updated_at"`
}

// ProjectResponsibilityRuntime 把四个外部副作用环节交给调用方；每个环节都
// 提供只读查询，恢复时先查真实状态，避免重复写入、送达或执行动作。
type ProjectResponsibilityRuntime interface {
	Write(ctx context.Context, rec ProjectResponsibilityRecord) error
	Written(ctx context.Context, rec ProjectResponsibilityRecord) (bool, error)
	Deliver(ctx context.Context, rec ProjectResponsibilityRecord) error
	Delivered(ctx context.Context, rec ProjectResponsibilityRecord) (bool, error)
	Act(ctx context.Context, rec ProjectResponsibilityRecord) error
	Acted(ctx context.Context, rec ProjectResponsibilityRecord) (bool, error)
}

type ProjectRecoveryOptions struct {
	Claimer    string                          `json:"claimer,omitempty"`
	CrashAfter ProjectResponsibilityCrashPoint `json:"crash_after,omitempty"`
}

type ProjectRecoveryStore struct {
	db  *sql.DB
	now func() time.Time
}

var (
	projectRecoveryMigrateMu sync.Mutex
	projectRecoveryMigrated  = map[*sql.DB]struct{}{}
)

const projectRecoverySchema = `
CREATE TABLE IF NOT EXISTS project_responsibility_records (
  action_id TEXT PRIMARY KEY,
  action_no INTEGER NOT NULL DEFAULT 0,
  root_id TEXT NOT NULL,
  project_id TEXT NOT NULL DEFAULT '',
  session_key TEXT NOT NULL DEFAULT '',
  task_id TEXT NOT NULL DEFAULT '',
  run_id TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL DEFAULT '',
  payload_json TEXT NOT NULL DEFAULT '{}',
  state TEXT NOT NULL DEFAULT 'pending',
  claimed_by TEXT NOT NULL DEFAULT '',
  written_at TEXT NOT NULL DEFAULT '',
  claimed_at TEXT NOT NULL DEFAULT '',
  delivered_at TEXT NOT NULL DEFAULT '',
  acted_at TEXT NOT NULL DEFAULT '',
  completed_at TEXT NOT NULL DEFAULT '',
  due_at TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_project_responsibility_due
  ON project_responsibility_records(state, root_id, project_id, due_at);
CREATE TABLE IF NOT EXISTS project_responsibility_dispatches (
  gap_id TEXT PRIMARY KEY,
  action_id TEXT NOT NULL,
  version TEXT NOT NULL,
  destination_kind TEXT NOT NULL,
  destination_ref TEXT NOT NULL,
  root_id TEXT NOT NULL,
  project_id TEXT NOT NULL DEFAULT '',
  dispatched_at TEXT NOT NULL
);
`

const projectResponsibilityColumns = `action_id, action_no, root_id, project_id, session_key,
task_id, run_id, body, payload_json, state, claimed_by, written_at, claimed_at,
delivered_at, acted_at, completed_at, due_at, created_at, updated_at`

func NewProjectRecoveryStore(db *sql.DB) *ProjectRecoveryStore {
	return &ProjectRecoveryStore{db: db, now: time.Now}
}

func (s *TaskStore) ProjectRecovery() *ProjectRecoveryStore {
	r := NewProjectRecoveryStore(s.db)
	if s.now != nil {
		r.now = s.now
	}
	return r
}

func (r *ProjectRecoveryStore) ensure() error {
	if r == nil || r.db == nil {
		return errors.New("project recovery: store not initialized")
	}
	projectRecoveryMigrateMu.Lock()
	_, done := projectRecoveryMigrated[r.db]
	projectRecoveryMigrateMu.Unlock()
	if done {
		return nil
	}
	if _, err := r.db.Exec(projectRecoverySchema); err != nil {
		return fmt.Errorf("project recovery: ensure schema: %w", err)
	}
	projectRecoveryMigrateMu.Lock()
	projectRecoveryMigrated[r.db] = struct{}{}
	projectRecoveryMigrateMu.Unlock()
	return nil
}

func (r *ProjectRecoveryStore) clockNow() time.Time {
	if r != nil && r.now != nil {
		return r.now().UTC()
	}
	return time.Now().UTC()
}

func normalizeResponsibilityRecord(rec ProjectResponsibilityRecord) ProjectResponsibilityRecord {
	rec.ActionID = strings.TrimSpace(rec.ActionID)
	rec.RootID = strings.TrimSpace(rec.RootID)
	rec.ProjectID = strings.TrimSpace(rec.ProjectID)
	rec.SessionKey = strings.TrimSpace(rec.SessionKey)
	rec.TaskID = strings.TrimSpace(rec.TaskID)
	rec.RunID = strings.TrimSpace(rec.RunID)
	rec.ClaimedBy = strings.TrimSpace(rec.ClaimedBy)
	if strings.TrimSpace(rec.PayloadJSON) == "" {
		rec.PayloadJSON = "{}"
	}
	if rec.State == "" {
		rec.State = ProjectResponsibilityPending
	}
	return rec
}

func (r *ProjectRecoveryStore) RecordResponsibility(ctx context.Context, rec ProjectResponsibilityRecord) (ProjectResponsibilityRecord, error) {
	if err := r.ensure(); err != nil {
		return ProjectResponsibilityRecord{}, err
	}
	rec = normalizeResponsibilityRecord(rec)
	if rec.ActionID == "" || rec.RootID == "" {
		return ProjectResponsibilityRecord{}, fmt.Errorf("%w: action id and root id required", ErrProjectRecoveryInvalid)
	}
	now := r.clockNow()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = now
	}
	_, err := r.db.ExecContext(ctx, `
INSERT INTO project_responsibility_records (`+projectResponsibilityColumns+`)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(action_id) DO NOTHING`,
		rec.ActionID, rec.ActionNo, rec.RootID, rec.ProjectID, rec.SessionKey,
		rec.TaskID, rec.RunID, rec.Body, rec.PayloadJSON, string(rec.State), rec.ClaimedBy,
		formatProjectWaitTime(rec.WrittenAt), formatProjectWaitTime(rec.ClaimedAt),
		formatProjectWaitTime(rec.DeliveredAt), formatProjectWaitTime(rec.ActedAt),
		formatProjectWaitTime(rec.CompletedAt), formatProjectWaitTime(rec.DueAt),
		formatProjectWaitTime(rec.CreatedAt), formatProjectWaitTime(rec.UpdatedAt))
	if err != nil {
		return ProjectResponsibilityRecord{}, fmt.Errorf("project recovery: insert record: %w", err)
	}
	existing, err := r.loadResponsibility(ctx, rec.ActionID)
	if err != nil {
		return ProjectResponsibilityRecord{}, err
	}
	if rec.ActionNo != existing.ActionNo || rec.RootID != existing.RootID || rec.ProjectID != existing.ProjectID ||
		rec.SessionKey != existing.SessionKey || rec.TaskID != existing.TaskID || rec.RunID != existing.RunID ||
		rec.Body != existing.Body || rec.PayloadJSON != existing.PayloadJSON || formatProjectWaitTime(rec.DueAt) != formatProjectWaitTime(existing.DueAt) {
		return ProjectResponsibilityRecord{}, fmt.Errorf("%w: %s", ErrProjectRecoveryConflict, rec.ActionID)
	}
	return existing, nil
}

func (r *ProjectRecoveryStore) GetResponsibility(ctx context.Context, actionID string) (ProjectResponsibilityRecord, error) {
	if err := r.ensure(); err != nil {
		return ProjectResponsibilityRecord{}, err
	}
	return r.loadResponsibility(ctx, strings.TrimSpace(actionID))
}

func (r *ProjectRecoveryStore) ListResponsibilities(ctx context.Context, rootID, projectID string) ([]ProjectResponsibilityRecord, error) {
	if err := r.ensure(); err != nil {
		return nil, err
	}
	query := `SELECT ` + projectResponsibilityColumns + ` FROM project_responsibility_records WHERE 1=1`
	var args []any
	if rootID = strings.TrimSpace(rootID); rootID != "" {
		query += ` AND root_id=?`
		args = append(args, rootID)
	}
	if projectID = strings.TrimSpace(projectID); projectID != "" {
		query += ` AND project_id=?`
		args = append(args, projectID)
	}
	query += ` ORDER BY due_at ASC, action_id ASC`
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("project recovery: list records: %w", err)
	}
	defer rows.Close()
	var out []ProjectResponsibilityRecord
	for rows.Next() {
		rec, err := scanResponsibilityRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (r *ProjectRecoveryStore) loadResponsibility(ctx context.Context, actionID string) (ProjectResponsibilityRecord, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+projectResponsibilityColumns+`
FROM project_responsibility_records WHERE action_id=?`, actionID)
	rec, err := scanResponsibilityRecord(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectResponsibilityRecord{}, fmt.Errorf("%w: %s", ErrProjectRecoveryNotFound, actionID)
	}
	return rec, err
}

func scanResponsibilityRecord(row scanner) (ProjectResponsibilityRecord, error) {
	var rec ProjectResponsibilityRecord
	var state string
	var written, claimed, delivered, acted, completed, due, created, updated string
	if err := row.Scan(&rec.ActionID, &rec.ActionNo, &rec.RootID, &rec.ProjectID,
		&rec.SessionKey, &rec.TaskID, &rec.RunID, &rec.Body, &rec.PayloadJSON, &state,
		&rec.ClaimedBy, &written, &claimed, &delivered, &acted, &completed, &due,
		&created, &updated); err != nil {
		return ProjectResponsibilityRecord{}, err
	}
	rec.State = ProjectResponsibilityState(state)
	rec.WrittenAt = parseProjectWaitTime(written)
	rec.ClaimedAt = parseProjectWaitTime(claimed)
	rec.DeliveredAt = parseProjectWaitTime(delivered)
	rec.ActedAt = parseProjectWaitTime(acted)
	rec.CompletedAt = parseProjectWaitTime(completed)
	rec.DueAt = parseProjectWaitTime(due)
	rec.CreatedAt = parseProjectWaitTime(created)
	rec.UpdatedAt = parseProjectWaitTime(updated)
	return rec, nil
}

func (r *ProjectRecoveryStore) setStage(ctx context.Context, actionID, column string, stamp time.Time) error {
	var query string
	switch column {
	case "written_at":
		query = `UPDATE project_responsibility_records SET written_at=?, updated_at=? WHERE action_id=? AND written_at=''`
	case "claimed_at":
		query = `UPDATE project_responsibility_records SET claimed_at=?, updated_at=? WHERE action_id=? AND claimed_at=''`
	case "delivered_at":
		query = `UPDATE project_responsibility_records SET delivered_at=?, updated_at=? WHERE action_id=? AND delivered_at=''`
	case "acted_at":
		query = `UPDATE project_responsibility_records SET acted_at=?, updated_at=? WHERE action_id=? AND acted_at=''`
	default:
		return fmt.Errorf("project recovery: unknown stage %q", column)
	}
	_, err := r.db.ExecContext(ctx, query, formatProjectWaitTime(stamp), formatProjectWaitTime(stamp), actionID)
	return err
}

func (r *ProjectRecoveryStore) setClaim(ctx context.Context, actionID, claimer string, stamp time.Time) error {
	_, err := r.db.ExecContext(ctx, `
UPDATE project_responsibility_records
SET claimed_by = CASE WHEN claimed_by='' THEN ? ELSE claimed_by END,
    claimed_at = ?, updated_at = ?
WHERE action_id=? AND claimed_at=''`,
		strings.TrimSpace(claimer), formatProjectWaitTime(stamp), formatProjectWaitTime(stamp), actionID)
	return err
}

func (r *ProjectRecoveryStore) complete(ctx context.Context, actionID string, stamp time.Time) error {
	_, err := r.db.ExecContext(ctx, `
UPDATE project_responsibility_records
SET state=?, completed_at=?, updated_at=? WHERE action_id=?`,
		string(ProjectResponsibilityCompleted), formatProjectWaitTime(stamp), formatProjectWaitTime(stamp), actionID)
	return err
}

// RunResponsibility 按真实副作用只补缺失环节；CrashAfter 只在测试中注入崩溃，
// 表示「副作用刚发生但本地进度尚未确认」。完成后的重跑不再调用任何环节。
// 同一进程内同一数据库的同一 ActionID 按动作串行，避免并发的检查/执行重复调用
// 外部副作用；不同动作可并行，等待随 ctx 取消。该约束不跨进程，也不代表外部
// 系统天然恰好一次。
func (r *ProjectRecoveryStore) RunResponsibility(
	ctx context.Context,
	rec ProjectResponsibilityRecord,
	runtime ProjectResponsibilityRuntime,
	opts ProjectRecoveryOptions,
) (ProjectResponsibilityRecord, error) {
	if r == nil || r.db == nil {
		return ProjectResponsibilityRecord{}, errors.New("project recovery: store not initialized")
	}
	rec = normalizeResponsibilityRecord(rec)
	if rec.ActionID == "" || rec.RootID == "" {
		return ProjectResponsibilityRecord{}, fmt.Errorf("%w: action id and root id required", ErrProjectRecoveryInvalid)
	}
	if runtime == nil {
		return ProjectResponsibilityRecord{}, fmt.Errorf("%w: runtime required", ErrProjectRecoveryInvalid)
	}
	release, err := acquireProjectRecoveryClaim(ctx, r.db, rec.ActionID)
	if err != nil {
		return ProjectResponsibilityRecord{}, err
	}
	defer release()
	if err := r.ensure(); err != nil {
		return ProjectResponsibilityRecord{}, err
	}
	// 登记和恢复共用身份核对；完成的记录也不能被不同请求复用。
	stored, err := r.RecordResponsibility(ctx, rec)
	if err != nil {
		return ProjectResponsibilityRecord{}, err
	}
	if stored.State == ProjectResponsibilityCompleted {
		return stored, nil
	}

	written, err := runtime.Written(ctx, stored)
	if err != nil {
		return stored, fmt.Errorf("project recovery: check written: %w", err)
	}
	if !written {
		if err := runtime.Write(ctx, stored); err != nil {
			return stored, fmt.Errorf("project recovery: write: %w", err)
		}
		if opts.CrashAfter == ProjectCrashAfterWrite {
			return stored, ErrProjectRecoveryCrash
		}
	}
	if err := r.setStage(ctx, stored.ActionID, "written_at", r.clockNow()); err != nil {
		return stored, err
	}

	if stored.ClaimedAt.IsZero() {
		if err := r.setClaim(ctx, stored.ActionID, opts.Claimer, r.clockNow()); err != nil {
			return stored, err
		}
		if opts.CrashAfter == ProjectCrashAfterClaim {
			return stored, ErrProjectRecoveryCrash
		}
	}

	delivered, err := runtime.Delivered(ctx, stored)
	if err != nil {
		return stored, fmt.Errorf("project recovery: check delivered: %w", err)
	}
	if !delivered {
		if err := runtime.Deliver(ctx, stored); err != nil {
			return stored, fmt.Errorf("project recovery: deliver: %w", err)
		}
		if opts.CrashAfter == ProjectCrashAfterDeliver {
			return stored, ErrProjectRecoveryCrash
		}
	}
	if err := r.setStage(ctx, stored.ActionID, "delivered_at", r.clockNow()); err != nil {
		return stored, err
	}

	acted, err := runtime.Acted(ctx, stored)
	if err != nil {
		return stored, fmt.Errorf("project recovery: check acted: %w", err)
	}
	if !acted {
		if err := runtime.Act(ctx, stored); err != nil {
			return stored, fmt.Errorf("project recovery: act: %w", err)
		}
		if opts.CrashAfter == ProjectCrashAfterAction {
			return stored, ErrProjectRecoveryCrash
		}
	}
	if err := r.setStage(ctx, stored.ActionID, "acted_at", r.clockNow()); err != nil {
		return stored, err
	}
	if err := r.complete(ctx, stored.ActionID, r.clockNow()); err != nil {
		return stored, err
	}
	return r.loadResponsibility(ctx, stored.ActionID)
}
