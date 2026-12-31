-- Migration: Create workflow_workers and workflow_worker_queue tables
-- Date: 2026-12-16
-- Scope: G-WTB (Worker lifecycle and binding)

-- workflow_workers table: Worker entity bound to a workflow node
CREATE TABLE IF NOT EXISTS workflow_workers (
  id TEXT PRIMARY KEY,
  task_id TEXT NOT NULL,
  node_id TEXT NOT NULL,
  attempt_id TEXT NOT NULL,
  session_key TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  model TEXT,
  generation INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL CHECK (status IN ('starting', 'running', 'idle', 'stopped', 'terminated')),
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
-- This enforces "one node, one active Worker" invariant
CREATE UNIQUE INDEX IF NOT EXISTS idx_workers_active
  ON workflow_workers(task_id, node_id)
  WHERE status IN ('starting', 'running', 'idle');

-- Index for session lookup
CREATE INDEX IF NOT EXISTS idx_workers_session ON workflow_workers(session_key);

-- workflow_worker_queue table: Persistent queue for Worker messages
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

-- Index for queue lookup by Worker
CREATE INDEX IF NOT EXISTS idx_worker_queue_worker ON workflow_worker_queue(worker_id, status);

-- Index for queue lookup by task
CREATE INDEX IF NOT EXISTS idx_worker_queue_task ON workflow_worker_queue(task_id, status);