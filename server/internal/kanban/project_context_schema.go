package kanban

import (
	"context"
	"database/sql"
	"errors"
)

// Project Router 2a 项目上下文与会话存储（G-WTQ）。
//
// 单独成文件：共享迁移入口与 schema.go 由主线整合，这里用幂等建表保证本单元
// 可独立验证；表只增不改，既有 router_sessions 的任务作用域行保持原样。
const schemaProjectContextDDL = `
CREATE TABLE IF NOT EXISTS project_router_selection (
 node_id TEXT NOT NULL, root_id TEXT NOT NULL, project_id TEXT NOT NULL,
 root_instance TEXT NOT NULL, revision INTEGER NOT NULL, agent TEXT NOT NULL, model TEXT NOT NULL, effort TEXT NOT NULL DEFAULT '',
 PRIMARY KEY(node_id,root_id,project_id,root_instance,revision)
);
CREATE TABLE IF NOT EXISTS project_contexts (
  project_id TEXT NOT NULL,
  context_key TEXT NOT NULL,
  owner_id TEXT NOT NULL,
  node_id TEXT NOT NULL,
  root_id TEXT NOT NULL,
  root_instance TEXT NOT NULL,
  revision INTEGER NOT NULL,
  task_id TEXT NOT NULL DEFAULT '',
  session_key TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (project_id, context_key)
);
CREATE INDEX IF NOT EXISTS idx_project_contexts_root ON project_contexts(root_id, project_id);
CREATE INDEX IF NOT EXISTS idx_project_contexts_task ON project_contexts(root_id, task_id);
CREATE TABLE IF NOT EXISTS project_context_sessions (
  project_id TEXT NOT NULL,
  context_key TEXT NOT NULL,
  project_owner_id TEXT NOT NULL DEFAULT '',
  root_id TEXT NOT NULL,
  session_key TEXT NOT NULL,
  agent TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  effort TEXT NOT NULL DEFAULT '',
  config_dir TEXT NOT NULL DEFAULT '',
  cwd TEXT NOT NULL DEFAULT '',
  prompt_hash TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  last_turn_at TEXT NOT NULL DEFAULT '',
  authorization_version INTEGER NOT NULL DEFAULT 0,
  turn_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (project_id, context_key)
);
CREATE INDEX IF NOT EXISTS idx_project_context_sessions_root ON project_context_sessions(root_id, status);
CREATE INDEX IF NOT EXISTS idx_project_context_sessions_key ON project_context_sessions(root_id, session_key);
`

func ensureProjectContextSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return errors.New("project context: db not initialized")
	}
	if _, err := db.ExecContext(ctx, schemaProjectOwnershipDDL); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, schemaProjectContextDDL); err != nil {
		return err
	}
	// Existing installations created the selection table with only agent and model.
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('project_router_selection') WHERE name='effort')`).Scan(&exists); err != nil {
		return err
	} else if exists {
		return ensureNativeTaskRoutes(ctx, db)
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE project_router_selection ADD COLUMN effort TEXT NOT NULL DEFAULT ''`); err != nil {
		// A second workspace may have completed the same migration.
		if ok, check := tableHasColumn(db, "project_router_selection", "effort"); check != nil || !ok {
			return err
		}
	}
	return ensureNativeTaskRoutes(ctx, db)
}
