package kanban

import (
	"context"
	"database/sql"
	"errors"
	"sync"
)

// Project Router 3b 打断动作账本表（G-WTQ）。共享迁移入口由主控串行接线；
// 本文件先以幂等惰性建表保证独立测试与旧库可用。
const schemaProjectInterruptDDL = `
CREATE TABLE IF NOT EXISTS project_interrupt_actions (
  root_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  decision_id TEXT NOT NULL,
  action_seq INTEGER NOT NULL,
  action_kind TEXT NOT NULL,
  body_hash TEXT NOT NULL DEFAULT '',
  node_id TEXT NOT NULL DEFAULT '',
  runflow_node_id TEXT NOT NULL DEFAULT '',
  session_key TEXT NOT NULL DEFAULT '',
  binding_version INTEGER NOT NULL DEFAULT 0,
  execution_gen INTEGER NOT NULL DEFAULT 0,
  instruction_seq INTEGER NOT NULL DEFAULT 0,
  task_version INTEGER NOT NULL DEFAULT 0,
  project_decision_version INTEGER NOT NULL DEFAULT 0,
  prior_turn_id TEXT NOT NULL DEFAULT '',
  process_generation INTEGER NOT NULL DEFAULT 0,
  active_turn_token TEXT NOT NULL DEFAULT '',
  active_turn_id TEXT NOT NULL DEFAULT '',
  durable_turn_id TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL,
  result_message TEXT NOT NULL DEFAULT '',
  error_code TEXT NOT NULL DEFAULT '',
  error_text TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (root_id, task_id, decision_id, action_seq)
);
CREATE INDEX IF NOT EXISTS idx_project_interrupt_actions_task
  ON project_interrupt_actions(root_id, task_id, state);
`

var projectInterruptSchemaDBs sync.Map

func ensureProjectInterruptSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return errors.New("project interrupt: db not initialized")
	}
	if _, ok := projectInterruptSchemaDBs.Load(db); ok {
		return nil
	}
	if _, err := db.ExecContext(ctx, schemaProjectInterruptDDL); err != nil {
		return err
	}
	projectInterruptSchemaDBs.Store(db, struct{}{})
	return nil
}
