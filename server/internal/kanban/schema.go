package kanban

import (
	"database/sql"
	"time"
)

// kanban 的 SQLite schema 全部在本文件维护。各 store 文件只保留迁移流程
// （补列、回填、索引）与查询，不再内联 CREATE TABLE。
//
// 约束：
//   - 已发布的建表语句不能改语义：已有库靠 CREATE TABLE IF NOT EXISTS 跳过，
//     新列只能追加 ALTER（见各迁移函数）或走新的迁移步骤。
//   - 同表只允许一份 CREATE。task_activities 与 continue_requests 历史上在
//     task_store_comments.go / activity_store.go / service_outbox.go 各写过一版，
//     列集不同、先执行者决定最终 schema；现在统一引用这里最宽的版本，旧库仍由
//     原来的 ALTER 列表补齐。
//   - 迁移顺序由 migrateSchema 固定；每个步骤成功后写入 schema_migrations，
//     供升级对账与 golden 测试读取。

// schemaMigrationsDDL 是迁移顺序账本。表本身不参与业务查询。
const schemaMigrationsDDL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	id TEXT PRIMARY KEY,
	applied_at TEXT NOT NULL
);`

// 迁移步骤 id 按执行顺序编号；已发布的 id 不再复用到别的步骤。
const (
	schemaStepTasks             = "001-tasks"
	schemaStepComments          = "002-comments"
	schemaStepActivities        = "003-task-activities"
	schemaStepRouter            = "004-router"
	schemaStepRouterEvents      = "005-router-events"
	schemaStepWorktrees         = "006-task-worktrees"
	schemaStepTaskEngines       = "007-task-engines"
	schemaStepWorkflowRuns      = "008-workflow-runs"
	schemaStepWorkflowRunEvents = "009-workflow-run-events"
)

// schemaStepIDs 是执行顺序的单一来源；测试用它校验账本。
var schemaStepIDs = []string{
	schemaStepTasks,
	schemaStepComments,
	schemaStepActivities,
	schemaStepRouter,
	schemaStepRouterEvents,
	schemaStepWorktrees,
	schemaStepTaskEngines,
	schemaStepWorkflowRuns,
	schemaStepWorkflowRunEvents,
}

// ensureSchemaMigrations 建账本表；migrateSchema 的每个步骤成功后调用 recordSchemaMigration。
func ensureSchemaMigrations(db *sql.DB) error {
	_, err := db.Exec(schemaMigrationsDDL)
	return err
}

// recordSchemaMigration 幂等登记一步。已登记的行保持首次 applied_at。
func recordSchemaMigration(db *sql.DB, id string) error {
	_, err := db.Exec(`INSERT OR IGNORE INTO schema_migrations (id, applied_at) VALUES (?, ?)`,
		id, time.Now().UTC().Format(time.RFC3339))
	return err
}

// appliedSchemaMigrations 按 id 升序返回已登记步骤，供诊断与测试。
func appliedSchemaMigrations(db *sql.DB) ([]string, error) {
	rows, err := db.Query(`SELECT id FROM schema_migrations ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// 核心任务 schema：tasks / stage_runs / task_events / task_completion / task_acceptance_items。
// 历史列由 migrateSchema 的 ALTER 列表补齐到旧库。
const schemaTasksDDL = `
CREATE TABLE IF NOT EXISTS tasks (
	id TEXT PRIMARY KEY,
	task_number INTEGER NOT NULL DEFAULT 0,
	root_id TEXT NOT NULL,
	task_template_id TEXT NOT NULL,
	task_template_name TEXT NOT NULL,
	template_snapshot_json TEXT NOT NULL,
	create_worktree INTEGER NOT NULL DEFAULT 0,
	worktree_branch_mode TEXT NOT NULL DEFAULT '',
	worktree_branch TEXT NOT NULL DEFAULT '',
	current_stage_index INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'pending',
	scheduler_admitted INTEGER NOT NULL DEFAULT 0,
	main_session_key TEXT NOT NULL DEFAULT '',
	result_summary TEXT NOT NULL DEFAULT '',
	worktree_root_id TEXT NOT NULL DEFAULT '',
	worktree_path TEXT NOT NULL DEFAULT '',
	worktree_built INTEGER NOT NULL DEFAULT 0,
	aux_ask_user_waiting INTEGER NOT NULL DEFAULT 0,
	aux_has_plan INTEGER NOT NULL DEFAULT 0,
	aux_has_todos INTEGER NOT NULL DEFAULT 0,
	aux_has_task INTEGER NOT NULL DEFAULT 0,
	aux_session_error TEXT NOT NULL DEFAULT '',
	labels_json TEXT NOT NULL DEFAULT '[]',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	completed_at TEXT NOT NULL DEFAULT '',
	archived_at TEXT NOT NULL DEFAULT '',
	archive_dismissed_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS stage_runs (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL,
	stage_index INTEGER NOT NULL,
	stage_name TEXT NOT NULL,
	role TEXT NOT NULL,
	status TEXT NOT NULL DEFAULT 'pending',
	session_key TEXT NOT NULL DEFAULT '',
	input TEXT NOT NULL DEFAULT '',
	rendered_prompt TEXT NOT NULL DEFAULT '',
	started_at TEXT NOT NULL DEFAULT '',
	finished_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS task_events (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL,
	stage_run_id TEXT NOT NULL DEFAULT '',
	type TEXT NOT NULL,
	payload_json TEXT NOT NULL DEFAULT '{}',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tasks_status_created ON tasks(status, created_at);
-- G-ZL 设备单库：编号按 root 独立，唯一性由 (root_id, task_number) 兜底；
-- 跨 root 同号合法（历史库单 root 时该索引等价于 task_number 全局唯一）。
CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_root_number ON tasks(root_id, task_number);
CREATE INDEX IF NOT EXISTS idx_stage_runs_task_stage ON stage_runs(task_id, stage_index, created_at);
CREATE INDEX IF NOT EXISTS idx_task_events_task_created ON task_events(task_id, created_at);
CREATE TABLE IF NOT EXISTS task_completion (
	task_id TEXT PRIMARY KEY,
	run_id TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	report_json TEXT NOT NULL DEFAULT '',
	verifier_key TEXT NOT NULL DEFAULT '',
	verifier_verdict TEXT NOT NULL DEFAULT '',
	decision_id TEXT NOT NULL DEFAULT '',
	repairs_used INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS task_acceptance_items (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL,
	run_id TEXT NOT NULL DEFAULT '',
	node_id TEXT NOT NULL DEFAULT '',
	seq INTEGER NOT NULL,
	text TEXT NOT NULL,
	evidence_class TEXT NOT NULL,
	status TEXT NOT NULL,
	evidence_ref TEXT NOT NULL DEFAULT '',
	rework_round INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_acceptance_task_run ON task_acceptance_items(task_id, run_id, seq);
-- 用户对 needs_user 完成缺口的确认。它是证据状态，不是聊天记录：完成门每次
-- 求值都读它，命中的缺口按已确认放行。run_id 为空表示直连任务。
CREATE TABLE IF NOT EXISTS task_completion_confirmations (
	task_id TEXT NOT NULL,
	run_id TEXT NOT NULL DEFAULT '',
	item_id TEXT NOT NULL,
	note TEXT NOT NULL DEFAULT '',
	confirmed_at TEXT NOT NULL,
	PRIMARY KEY (task_id, run_id, item_id)
);
`

// 活动流（含运行关联与提示词回查索引）。这是唯一一份 task_activities 建表；
// migrateComments 与 migrateTaskActivities 都复用它。
const schemaTaskActivitiesDDL = `
CREATE TABLE IF NOT EXISTS task_activities (
	id TEXT NOT NULL,
	task_id TEXT NOT NULL,
	type TEXT NOT NULL DEFAULT 'user_comment',
	author TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL DEFAULT '',
	body TEXT NOT NULL DEFAULT '',
	workflow_choice TEXT NOT NULL DEFAULT 'empty',
	workflow_version_id TEXT NOT NULL DEFAULT '',
	root_id TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '',
	severity TEXT NOT NULL DEFAULT '',
	class TEXT NOT NULL DEFAULT '',
	session_key TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL DEFAULT '',
	tool_use_id TEXT NOT NULL DEFAULT '',
	run_id TEXT NOT NULL DEFAULT '',
	node_run_id TEXT NOT NULL DEFAULT '',
	reply_to_id TEXT NOT NULL DEFAULT '',
	router_decision_id TEXT NOT NULL DEFAULT '',
	purpose TEXT NOT NULL DEFAULT '',
	ordinal INTEGER NOT NULL DEFAULT 0,
	hidden INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL DEFAULT '',
	completed_at TEXT NOT NULL DEFAULT '',
	last_output_at TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (task_id, id)
);`

// 留言投递：continue_requests / node_runs / outbox_items 与索引。
// continue_requests 只此一份建表，富列直接在最宽版本里，旧库由 migrateComments 的 ALTER 补齐。
//
// status 默认值取 'queued' 而不是 service_outbox.go 原来的 'recorded'：所有写入
// 都显式带 status，默认值从未被读取；而线上库都是 migrateComments 的窄 DDL 建的
// （'queued'），取 'queued' 才能让新库与升级库的 PRAGMA table_info 完全一致。
const schemaOutboxDDL = `
CREATE TABLE IF NOT EXISTS continue_requests (
	request_id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL,
	comment_id TEXT NOT NULL,
	root_id TEXT NOT NULL DEFAULT '',
	node_run_id TEXT NOT NULL DEFAULT '',
	session_key TEXT NOT NULL DEFAULT '',
	message TEXT NOT NULL DEFAULT '',
	author TEXT NOT NULL DEFAULT '',
	workflow_choice TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'queued',
	prev_attempt_id TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE(task_id, comment_id)
);
CREATE TABLE IF NOT EXISTS node_runs (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL,
	root_id TEXT NOT NULL DEFAULT '',
	session_key TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'active',
	attempt INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS outbox_items (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL,
	request_id TEXT NOT NULL,
	node_run_id TEXT NOT NULL DEFAULT '',
	session_key TEXT NOT NULL DEFAULT '',
	message TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'recorded',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_continue_requests_task ON continue_requests(task_id, created_at);
CREATE INDEX IF NOT EXISTS idx_outbox_items_task_status ON outbox_items(task_id, status, created_at);
CREATE INDEX IF NOT EXISTS idx_node_runs_task ON node_runs(task_id, created_at);
`

// Task Router 台账：会话、决策、任务态、启动副作用。
const schemaRouterTablesDDL = `
CREATE TABLE IF NOT EXISTS router_sessions (
  scope        TEXT NOT NULL,
  owner_id     TEXT NOT NULL,
  root_id      TEXT NOT NULL,
  session_key  TEXT NOT NULL,
  agent        TEXT NOT NULL DEFAULT '',
  model        TEXT NOT NULL DEFAULT '',
  effort       TEXT NOT NULL DEFAULT '',
  config_dir   TEXT NOT NULL DEFAULT '',
  cwd          TEXT NOT NULL DEFAULT '',
  prompt_hash  TEXT NOT NULL DEFAULT '',
  status       TEXT NOT NULL,
  last_error   TEXT NOT NULL DEFAULT '',
  last_turn_at TEXT NOT NULL DEFAULT '',
  created_at   TEXT NOT NULL,
  updated_at   TEXT NOT NULL,
  PRIMARY KEY (scope, owner_id)
);
CREATE TABLE IF NOT EXISTS router_decisions (
  id                     TEXT PRIMARY KEY,
  task_id                TEXT NOT NULL,
  root_id                TEXT NOT NULL,
  scope                  TEXT NOT NULL DEFAULT 'task',
  owner_id               TEXT NOT NULL DEFAULT '',
  user_activity_id       TEXT NOT NULL DEFAULT '',
  placeholder_activity_id TEXT NOT NULL DEFAULT '',
  trigger_kind           TEXT NOT NULL,
  trigger_ref            TEXT NOT NULL DEFAULT '',
  had_tool_calls         INTEGER NOT NULL DEFAULT 0,
  router_session_key     TEXT NOT NULL DEFAULT '',
  turn_id                TEXT NOT NULL,
  brief_hash             TEXT NOT NULL DEFAULT '',
  brief_json             TEXT NOT NULL DEFAULT '{}',
  actions_json           TEXT NOT NULL DEFAULT '[]',
  status                 TEXT NOT NULL,
  applied_seq            INTEGER NOT NULL DEFAULT 0,
  legacy_action_json     TEXT NOT NULL DEFAULT '',
  agreement              TEXT NOT NULL DEFAULT '',
  error                  TEXT NOT NULL DEFAULT '',
  latency_ms             INTEGER NOT NULL DEFAULT 0,
  prompt_tokens          INTEGER NOT NULL DEFAULT 0,
  completion_tokens      INTEGER NOT NULL DEFAULT 0,
  created_at             TEXT NOT NULL,
  updated_at             TEXT NOT NULL,
  UNIQUE(task_id, turn_id)
);
CREATE INDEX IF NOT EXISTS idx_router_decisions_task_created ON router_decisions(task_id, created_at);
CREATE INDEX IF NOT EXISTS idx_router_decisions_status ON router_decisions(status, updated_at);
CREATE TABLE IF NOT EXISTS router_task_state (
  task_id            TEXT PRIMARY KEY,
  root_id            TEXT NOT NULL,
  active_kind        TEXT NOT NULL DEFAULT '',
  active_ref_id      TEXT NOT NULL DEFAULT '',
  active_activity_id TEXT NOT NULL DEFAULT '',
  updated_at         TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS router_launch_effects (
  decision_id  TEXT NOT NULL,
  seq          INTEGER NOT NULL,
  kind         TEXT NOT NULL,
  started      INTEGER NOT NULL DEFAULT 0,
  activity_id  TEXT NOT NULL DEFAULT '',
  run_id       TEXT NOT NULL DEFAULT '',
  created_at   TEXT NOT NULL,
  started_at   TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (decision_id, seq)
);
`

// Router 生命周期事件账本。
const schemaRouterEventsDDL = `
CREATE TABLE IF NOT EXISTS router_events (
  id                 TEXT PRIMARY KEY,
  root_id            TEXT NOT NULL,
  task_id            TEXT NOT NULL,
  run_id             TEXT NOT NULL DEFAULT '',
  kind               TEXT NOT NULL,
  instance_key       TEXT NOT NULL,
  unique_key         TEXT NOT NULL,
  user_activity_id   TEXT NOT NULL DEFAULT '',
  turn_id            TEXT NOT NULL DEFAULT '',
  parent_turn_id     TEXT NOT NULL DEFAULT '',
  chain_depth        INTEGER NOT NULL DEFAULT 0,
  source_decision_id TEXT NOT NULL DEFAULT '',
  attempt            INTEGER NOT NULL DEFAULT 0,
  event_schema       TEXT NOT NULL DEFAULT '',
  category           TEXT NOT NULL DEFAULT '',
  subtype            TEXT NOT NULL DEFAULT '',
  parent_event_id    TEXT NOT NULL DEFAULT '',
  node_id            TEXT NOT NULL DEFAULT '',
  execution_segment  TEXT NOT NULL DEFAULT '',
  agent              TEXT NOT NULL DEFAULT '',
  harness            TEXT NOT NULL DEFAULT '',
  model              TEXT NOT NULL DEFAULT '',
  trigger            TEXT NOT NULL DEFAULT '',
  purpose            TEXT NOT NULL DEFAULT '',
  summary            TEXT NOT NULL DEFAULT '',
  artifact_ref       TEXT NOT NULL DEFAULT '',
  payload_json       TEXT NOT NULL DEFAULT '{}',
  step_id            TEXT NOT NULL DEFAULT '',
  step_kind          TEXT NOT NULL DEFAULT '',
  step_seq           INTEGER NOT NULL DEFAULT 0,
  status             TEXT NOT NULL,
  claimed_by         TEXT NOT NULL DEFAULT '',
  claimed_at         TEXT NOT NULL DEFAULT '',
  completed_at       TEXT NOT NULL DEFAULT '',
  last_error         TEXT NOT NULL DEFAULT '',
  created_at         TEXT NOT NULL,
  updated_at         TEXT NOT NULL,
  UNIQUE(unique_key)
);
CREATE INDEX IF NOT EXISTS idx_router_events_pending ON router_events(status, created_at, id);
CREATE INDEX IF NOT EXISTS idx_router_events_task ON router_events(task_id, created_at);
`

// 工作流运行快照与 NodeRun 尝试。
const schemaWorkflowRunsDDL = `
CREATE TABLE IF NOT EXISTS workflow_runs (
 id TEXT PRIMARY KEY, task_id TEXT NOT NULL, version TEXT NOT NULL DEFAULT '',
 revision INTEGER NOT NULL DEFAULT 1, graph_json TEXT NOT NULL,
 node_states_json TEXT NOT NULL DEFAULT '{}', node_outputs_json TEXT NOT NULL DEFAULT '{}',
 selected_routes_json TEXT NOT NULL DEFAULT '{}', loop_state_json TEXT NOT NULL DEFAULT '{}',
 loop_exit_expr_json TEXT NOT NULL DEFAULT '{}', created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 integration_branch TEXT NOT NULL DEFAULT '',
 triggered_by TEXT NOT NULL DEFAULT '', activity_id TEXT NOT NULL DEFAULT '',
 session_key TEXT NOT NULL DEFAULT '', holds_used INTEGER NOT NULL DEFAULT 0,
 graph_hash TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_workflow_runs_task ON workflow_runs(task_id);
CREATE INDEX IF NOT EXISTS idx_workflow_runs_task_created ON workflow_runs(task_id,created_at DESC);
CREATE TABLE IF NOT EXISTS workflow_node_runs (
 id TEXT PRIMARY KEY, run_id TEXT NOT NULL, node_id TEXT NOT NULL, loop_path TEXT NOT NULL DEFAULT '',
 iteration INTEGER NOT NULL DEFAULT 0, attempt INTEGER NOT NULL DEFAULT 1,
 agent TEXT NOT NULL DEFAULT '', harness TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '',
 capability_basis TEXT NOT NULL DEFAULT '',
 session_key TEXT NOT NULL DEFAULT '', status TEXT NOT NULL, input_json TEXT NOT NULL DEFAULT '{}',
 output_json TEXT NOT NULL DEFAULT '{}', started_at TEXT NOT NULL DEFAULT '', finished_at TEXT NOT NULL DEFAULT '',
 prev_attempt_id TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 worktree_id TEXT NOT NULL DEFAULT '', worktree_path TEXT NOT NULL DEFAULT '', worktree_branch TEXT NOT NULL DEFAULT '',
 not_before TEXT NOT NULL DEFAULT '', last_output_at TEXT NOT NULL DEFAULT '',
 UNIQUE(run_id,node_id,loop_path,iteration,attempt)
);
CREATE INDEX IF NOT EXISTS idx_workflow_node_runs_run ON workflow_node_runs(run_id,created_at);
`

// append-only 的 Run 事件账本。
const schemaWorkflowRunEventsDDL = `
CREATE TABLE IF NOT EXISTS workflow_run_events (
	run_id TEXT NOT NULL,
	seq INTEGER NOT NULL,
	type TEXT NOT NULL,
	node_id TEXT NOT NULL DEFAULT '',
	node_run_id TEXT NOT NULL DEFAULT '',
	attempt INTEGER NOT NULL DEFAULT 0,
	payload_json TEXT NOT NULL DEFAULT '{}',
	created_at TEXT NOT NULL,
	PRIMARY KEY (run_id, seq)
);
CREATE INDEX IF NOT EXISTS idx_workflow_run_events_node ON workflow_run_events(run_id, node_id, node_run_id, seq);
`

// 多 worktree 注册表。
const schemaTaskWorktreesDDL = `
CREATE TABLE IF NOT EXISTS task_worktrees (
	task_id TEXT NOT NULL,
	worktree_id TEXT NOT NULL,
	branch TEXT NOT NULL DEFAULT '',
	path TEXT NOT NULL DEFAULT '',
	root_id TEXT NOT NULL DEFAULT '',
	node_run_id TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT 'active',
	merged_commit TEXT NOT NULL DEFAULT '',
	conflict_files_json TEXT NOT NULL DEFAULT '[]',
	conflict_output TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (task_id, worktree_id)
);
CREATE INDEX IF NOT EXISTS idx_task_worktrees_task ON task_worktrees(task_id, state);
CREATE INDEX IF NOT EXISTS idx_task_worktrees_path ON task_worktrees(path);
CREATE INDEX IF NOT EXISTS idx_task_worktrees_node_run ON task_worktrees(node_run_id);
`

// 任务执行引擎绑定（legacy / workflow）。
const schemaTaskEnginesDDL = `
CREATE TABLE IF NOT EXISTS task_execution_engines (
	task_id TEXT PRIMARY KEY,
	engine TEXT NOT NULL DEFAULT 'legacy',
	workflow_run_id TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);
`


// Worker lifecycle and binding (G-WTB: one node, one active Worker).
const schemaWorkflowWorkersDDL = `
CREATE TABLE IF NOT EXISTS workflow_workers (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL,
	node_id TEXT NOT NULL,
	attempt_id TEXT NOT NULL,
	session_key TEXT NOT NULL,
	agent_name TEXT NOT NULL,
	model TEXT,
	generation INTEGER NOT NULL DEFAULT 1,
	status TEXT NOT NULL CHECK (status IN ('starting', 'running', 'idle', 'stopping', 'stopped', 'terminated')),
	process_id INTEGER,
	process_pgid INTEGER,
	worktree_path TEXT,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	terminated_at TEXT,
	FOREIGN KEY (task_id) REFERENCES tasks(id),
	FOREIGN KEY (node_id) REFERENCES workflow_nodes(node_id),
	FOREIGN KEY (attempt_id) REFERENCES workflow_node_runs(id)
);

-- Unique constraint: at most one active Worker per (task_id, node_id)
CREATE UNIQUE INDEX IF NOT EXISTS idx_workers_active
	ON workflow_workers(task_id, node_id)
	WHERE status IN ('starting', 'running', 'idle');

CREATE INDEX IF NOT EXISTS idx_workers_session ON workflow_workers(session_key);

-- Worker queue persistence
CREATE TABLE IF NOT EXISTS workflow_worker_queue (
	id TEXT PRIMARY KEY,
	worker_id TEXT NOT NULL,
	task_id TEXT NOT NULL,
	body TEXT NOT NULL,
	mode TEXT NOT NULL CHECK (mode IN ('queue', 'steer', 'interrupt')),
	status TEXT NOT NULL CHECK (status IN ('queued', 'consumed', 'failed')),
	created_at TEXT NOT NULL,
	consumed_at TEXT,
	FOREIGN KEY (worker_id) REFERENCES workflow_workers(id)
);

CREATE INDEX IF NOT EXISTS idx_worker_queue_worker ON workflow_worker_queue(worker_id, status);
CREATE INDEX IF NOT EXISTS idx_worker_queue_task ON workflow_worker_queue(task_id, status);
`


// Park table for waiting_user state persistence (G-WSZ: recover on restart).
const schemaWorkflowNodeParksDDL = `
CREATE TABLE IF NOT EXISTS workflow_node_parks (
	node_run_id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL,
	question TEXT NOT NULL,
	answered BOOLEAN NOT NULL DEFAULT FALSE,
	answer TEXT,
	parked_at TEXT NOT NULL,
	answered_at TEXT,
	FOREIGN KEY (node_run_id) REFERENCES workflow_node_runs(id)
);

CREATE INDEX IF NOT EXISTS idx_parks_task ON workflow_node_parks(task_id, answered);
`


// Backoff state for probe/reconcile loops (G-WSZ: SQLITE_BUSY handling).
const schemaProbeBackoffStateDDL = `
CREATE TABLE IF NOT EXISTS probe_backoff_state (
	probe_type TEXT PRIMARY KEY,
	last_backoff_at TEXT NOT NULL DEFAULT '',
	backoff_count INTEGER NOT NULL DEFAULT 0,
	current_delay_seconds INTEGER NOT NULL DEFAULT 0
);
`
