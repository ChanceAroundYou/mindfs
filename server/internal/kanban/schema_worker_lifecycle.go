package kanban

// Park 的表结构（G-WSZ）。
//
// 单独成文件是因为 schema.go 已经顶到 500 行硬棘轮（TestAllGoFilesStayBelowTheHardLine）：
// 新增的表继续往里塞会把整个文件顶过线。DDL 常量放这里，执行仍在 task_store_migrate.go。
//
// G-WTL（2026-12-17）：workflow_workers / workflow_worker_queue / probe_backoff_state
// 的 DDL 与全部读写方已删 —— 生产代码从不往这些表写行（唯一写方是没人调用的
// MigrateExistingAttemptsToWorkers），GetActiveWorker 永远返回 nil。
// 存量库里的旧表留着不动。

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
