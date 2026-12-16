package kanban

// Worker / park / backoff 的表结构（G-WTB、G-WSZ）。
//
// 单独成文件是因为 schema.go 已经顶到 500 行硬棘轮（TestAllGoFilesStayBelowTheHardLine）：
// 新增的表继续往里塞会把整个文件顶过线。DDL 常量放这里，执行仍在 task_store_migrate.go。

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
