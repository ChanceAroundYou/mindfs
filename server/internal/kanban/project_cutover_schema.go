package kanban

import (
	"context"
	"database/sql"
)

// Project Router 8b 单节点、单任务调度归属切换的持久表（G-WTQ，
// docs/plans/2026-12-23-task-lifecycle.md 的 8b）。
//
// 只增不减：既有表不改。由本单元在每次入口调用前幂等建表，主线整合时可
// 并入统一迁移步骤。缺记录一律视为旧方（legacy）活跃；冻结与回退保留原行。
const schemaProjectCutoverDDL = `
CREATE TABLE IF NOT EXISTS project_task_cutover (
  root_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  project_id TEXT NOT NULL,
  context_key TEXT NOT NULL,
  owner_id TEXT NOT NULL,
  node_id TEXT NOT NULL,
  root_instance TEXT NOT NULL,
  binding_revision INTEGER NOT NULL,
  binding_task_id TEXT NOT NULL,
  session_key TEXT NOT NULL,
  owner_side TEXT NOT NULL CHECK (owner_side IN ('legacy','project')),
  phase TEXT NOT NULL CHECK (phase IN ('active','frozen')),
  generation INTEGER NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (root_id, task_id)
);
CREATE TABLE IF NOT EXISTS project_task_cutover_claims (
  root_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  effect_id TEXT NOT NULL,
  side TEXT NOT NULL CHECK (side IN ('legacy','project')),
  state TEXT NOT NULL CHECK (state IN ('claimed','resolved','unknown')),
  generation INTEGER NOT NULL,
  binding_revision INTEGER NOT NULL,
  binding_hash TEXT NOT NULL,
  evidence_json TEXT NOT NULL DEFAULT '',
  run_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (root_id, task_id, effect_id)
);
CREATE INDEX IF NOT EXISTS idx_project_task_cutover_claims_unresolved
  ON project_task_cutover_claims(root_id, task_id, state);
`

func ensureProjectCutoverSchema(ctx context.Context, db *sql.DB) error {
	if err := ensureProjectContextSchema(ctx, db); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, schemaProjectCutoverDDL)
	return err
}
