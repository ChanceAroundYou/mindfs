package mindfs

import (
	"context"
	"database/sql"
)

// Existing effect IDs are durable, including effects already in flight at upgrade.
// The historical table name is a storage detail, not a choice of scheduler.
const schemaProjectCutoverDDL = `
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
	return ensureProjectContextSchema(ctx, db)
}
