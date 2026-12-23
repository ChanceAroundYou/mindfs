package kanban

// Project Router 1b 执行归属的表结构（G-WTQ）。
//
// 单独成文件：schema.go 已接近 500 行硬棘轮（TestAllGoFilesStayBelowTheHardLine）。
// 全部是只增不减的新表，由 013-project-ownership 迁移步骤幂等建表；不修改既有表。
const schemaProjectOwnershipDDL = `
CREATE TABLE IF NOT EXISTS project_owners (
  project_id TEXT PRIMARY KEY,
  owner_id TEXT NOT NULL,
  node_id TEXT NOT NULL,
  root_id TEXT NOT NULL,
  root_instance TEXT NOT NULL,
  revision INTEGER NOT NULL,
  decision_version INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS project_entity_refs (
  project_id TEXT NOT NULL,
  node_id TEXT NOT NULL,
  root_id TEXT NOT NULL,
  root_instance TEXT NOT NULL,
  revision INTEGER NOT NULL,
  entity_kind TEXT NOT NULL,
  entity_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (project_id, node_id, root_id, entity_kind, entity_id)
);
CREATE INDEX IF NOT EXISTS idx_project_entity_refs_project ON project_entity_refs(project_id);
CREATE TABLE IF NOT EXISTS project_decisions (
  project_id TEXT NOT NULL,
  decision_id TEXT NOT NULL,
  version INTEGER NOT NULL,
  request_id TEXT NOT NULL UNIQUE,
  kind TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (project_id, decision_id),
  UNIQUE (project_id, version)
);
CREATE INDEX IF NOT EXISTS idx_project_decisions_version ON project_decisions(project_id, version);
CREATE TABLE IF NOT EXISTS project_target_receipts (
  request_id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  node_id TEXT NOT NULL,
  root_id TEXT NOT NULL,
  root_instance TEXT NOT NULL,
  revision INTEGER NOT NULL,
  kind TEXT NOT NULL,
  payload_hash TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  receipt_json TEXT NOT NULL,
  applied_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_project_target_receipts_project ON project_target_receipts(project_id);
CREATE TABLE IF NOT EXISTS project_forward_refs (
  request_id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  node_id TEXT NOT NULL,
  root_id TEXT NOT NULL,
  root_instance TEXT NOT NULL,
  revision INTEGER NOT NULL,
  kind TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  payload_hash TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','delivered','unknown')),
  attempts INTEGER NOT NULL DEFAULT 0,
  receipt_json TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  delivered_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_project_forward_refs_state ON project_forward_refs(state, created_at);
CREATE TABLE IF NOT EXISTS project_local_messages (
  request_id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  node_id TEXT NOT NULL,
  root_id TEXT NOT NULL,
  root_instance TEXT NOT NULL,
  revision INTEGER NOT NULL,
  task_id TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_project_local_messages_scope ON project_local_messages(project_id, node_id, root_id);
CREATE TABLE IF NOT EXISTS project_local_observations (
  request_id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  node_id TEXT NOT NULL,
  root_id TEXT NOT NULL,
  root_instance TEXT NOT NULL,
  revision INTEGER NOT NULL,
  action_id TEXT NOT NULL,
  summary TEXT NOT NULL,
  result_json TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_project_local_observations_scope ON project_local_observations(project_id, node_id, root_id);
CREATE TABLE IF NOT EXISTS project_authorized_actions (
  project_id TEXT NOT NULL,
  node_id TEXT NOT NULL,
  root_id TEXT NOT NULL,
  root_instance TEXT NOT NULL,
  revision INTEGER NOT NULL,
  action_id TEXT NOT NULL,
  scope TEXT NOT NULL DEFAULT '',
  recorded_at TEXT NOT NULL,
  PRIMARY KEY (project_id, node_id, root_id, action_id)
);
CREATE TABLE IF NOT EXISTS project_stops (
  request_id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  node_id TEXT NOT NULL,
  root_id TEXT NOT NULL,
  root_instance TEXT NOT NULL,
  revision INTEGER NOT NULL,
  action_id TEXT NOT NULL,
  target_node_id TEXT NOT NULL,
  target_root_id TEXT NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('confirmed','unconfirmed')),
  created_at TEXT NOT NULL,
  confirmed_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_project_stops_action ON project_stops(project_id, node_id, root_id, action_id);
`
