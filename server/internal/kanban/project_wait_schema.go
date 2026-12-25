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

// 4a 持久等待表的独立迁移入口。总迁移接线由主控串行处理；WaitSet 首次使用
// 也会惰性建表，因此单独依赖本单元的节点库无需改共享迁移文件即可工作。
const schemaProjectWaitDDL = `
CREATE TABLE IF NOT EXISTS project_waits (
  wait_id TEXT PRIMARY KEY,
  root_id TEXT NOT NULL,
  project_id TEXT NOT NULL DEFAULT '',
  session_key TEXT NOT NULL DEFAULT '',
  task_id TEXT NOT NULL DEFAULT '',
  owner_ref TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  mode TEXT NOT NULL CHECK (mode IN ('any','all')),
  paused INTEGER NOT NULL DEFAULT 0 CHECK (paused IN (0,1)),
  status TEXT NOT NULL DEFAULT 'waiting' CHECK (status IN ('waiting','satisfied','exception','cancelled')),
  cursor TEXT NOT NULL DEFAULT '',
  target_json TEXT NOT NULL DEFAULT '{}',
  trigger_source_kind TEXT NOT NULL DEFAULT '',
  trigger_source_id TEXT NOT NULL DEFAULT '',
  trigger_change_version TEXT NOT NULL DEFAULT '',
  trigger_reason TEXT NOT NULL DEFAULT '',
  trigger_evidence_json TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  settled_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS project_wait_conditions (
  wait_id TEXT NOT NULL,
  condition_id TEXT NOT NULL,
  position INTEGER NOT NULL DEFAULT 0,
  source_kind TEXT NOT NULL,
  source_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  expect TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','satisfied','exception','cancelled')),
  seen_version TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  evidence_json TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  settled_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (wait_id, condition_id)
);
CREATE TABLE IF NOT EXISTS project_wait_signals (
  wait_id TEXT NOT NULL,
  source_kind TEXT NOT NULL,
  source_id TEXT NOT NULL,
  change_version TEXT NOT NULL,
  condition_id TEXT NOT NULL DEFAULT '',
  observation_status TEXT NOT NULL CHECK (observation_status IN ('pending','satisfied','exception')),
  run_id TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  evidence_json TEXT NOT NULL DEFAULT '',
  received_at TEXT NOT NULL,
  PRIMARY KEY (wait_id, source_kind, source_id, change_version)
);
CREATE TABLE IF NOT EXISTS project_wait_wakeups (
  wakeup_id TEXT PRIMARY KEY,
  wait_id TEXT NOT NULL,
  root_id TEXT NOT NULL,
  project_id TEXT NOT NULL DEFAULT '',
  session_key TEXT NOT NULL DEFAULT '',
  task_id TEXT NOT NULL DEFAULT '',
  owner_ref TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  target_json TEXT NOT NULL DEFAULT '{}',
  source_kind TEXT NOT NULL,
  source_id TEXT NOT NULL,
  change_version TEXT NOT NULL,
  outcome TEXT NOT NULL CHECK (outcome IN ('satisfied','exception')),
  reason TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','claimed','done','failed','cancelled')),
  attempts INTEGER NOT NULL DEFAULT 0,
  claimed_by TEXT NOT NULL DEFAULT '',
  claimed_at TEXT NOT NULL DEFAULT '',
  due_at TEXT NOT NULL,
  last_error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  completed_at TEXT NOT NULL DEFAULT '',
  UNIQUE (wait_id, source_kind, source_id, change_version)
);
CREATE INDEX IF NOT EXISTS idx_project_wait_owner_task
  ON project_waits(root_id, owner_ref, task_id, session_key);
CREATE INDEX IF NOT EXISTS idx_project_wait_conditions_wait
  ON project_wait_conditions(wait_id, position, condition_id);
CREATE INDEX IF NOT EXISTS idx_project_wait_wakeups_pending
  ON project_wait_wakeups(status, due_at, created_at, wakeup_id);
`

var (
	projectWaitMigrateMu sync.Mutex
	projectWaitMigrated  = map[*sql.DB]struct{}{}
)

// MigrateProjectWaitSchema 幂等创建持久等待、条件、信号去重与唤醒账本表。
// 独立函数供总迁移入口串行接线；不修改其他任务的迁移文件。
func MigrateProjectWaitSchema(db *sql.DB) error {
	if db == nil {
		return errors.New("project wait schema requires database")
	}
	if _, err := db.Exec(schemaProjectWaitDDL); err != nil {
		return fmt.Errorf("project wait: create schema: %w", err)
	}
	return nil
}

func ensureProjectWaitSchema(db *sql.DB) error {
	if db == nil {
		return errors.New("project wait: store not initialized")
	}
	projectWaitMigrateMu.Lock()
	_, done := projectWaitMigrated[db]
	projectWaitMigrateMu.Unlock()
	if done {
		return nil
	}
	if err := MigrateProjectWaitSchema(db); err != nil {
		return err
	}
	projectWaitMigrateMu.Lock()
	projectWaitMigrated[db] = struct{}{}
	projectWaitMigrateMu.Unlock()
	return nil
}

// fixed-width UTC time keeps lexicographic SQL comparisons correct for due/reclaim.
const projectWaitTimeLayout = "2006-01-02T15:04:05.000000000Z"

func formatProjectWaitTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(projectWaitTimeLayout)
}

func parseProjectWaitTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

func (p *ProjectWaitStore) clockNow() time.Time {
	if p != nil && p.now != nil {
		return p.now().UTC()
	}
	return time.Now().UTC()
}

type projectWaitExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}
