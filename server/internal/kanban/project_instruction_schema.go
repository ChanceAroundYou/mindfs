package kanban

import (
	"context"
	"database/sql"
	"errors"
	"sync"
)

// Project Router 3b 指令顺序账本表（G-WTQ）。共享迁移入口由主控串行接线；
// 本文件先以幂等惰性建表保证独立测试与旧库可用。
const schemaProjectInstructionDDL = `
CREATE TABLE IF NOT EXISTS project_task_versions (
  root_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  version INTEGER NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (root_id, task_id)
);
CREATE TABLE IF NOT EXISTS project_instruction_changes (
  root_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  seq INTEGER NOT NULL,
  message_id TEXT NOT NULL DEFAULT '',
  idempotency_key TEXT NOT NULL,
  source TEXT NOT NULL,
  body TEXT NOT NULL,
  body_hash TEXT NOT NULL,
  state TEXT NOT NULL,
  superseded_by INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (root_id, task_id, seq)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_project_instruction_changes_key
  ON project_instruction_changes(root_id, task_id, idempotency_key);
`

var projectInstructionSchemaDBs sync.Map

func ensureProjectInstructionSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return errors.New("project instruction: db not initialized")
	}
	if _, ok := projectInstructionSchemaDBs.Load(db); ok {
		return nil
	}
	if _, err := db.ExecContext(ctx, schemaProjectInstructionDDL); err != nil {
		return err
	}
	projectInstructionSchemaDBs.Store(db, struct{}{})
	return nil
}
