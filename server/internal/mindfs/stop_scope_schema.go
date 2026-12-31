package mindfs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Project Router 3c 停止范围与撤权账本。总迁移入口由主控串行接线；本单元
// 首次使用惰性建表并安装调度闸触发器，不改共享 schema.go。
const stopScopeTablesDDL = `
CREATE TABLE IF NOT EXISTS stop_scopes (
  scope_id TEXT PRIMARY KEY,
  root_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  runflow_node_id TEXT NOT NULL DEFAULT '',
  execution_gen INTEGER NOT NULL DEFAULT 0,
  session_key TEXT NOT NULL DEFAULT '',
  external_job_id TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'sealed',
  terminal INTEGER NOT NULL DEFAULT 0,
  terminal_status TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  actor TEXT NOT NULL DEFAULT '',
  result_json TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  confirmed_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_stop_scopes_task_state ON stop_scopes(task_id, state, terminal);
CREATE INDEX IF NOT EXISTS idx_stop_scopes_node ON stop_scopes(runflow_node_id, state);
CREATE TABLE IF NOT EXISTS stop_scope_workers (
  task_id TEXT NOT NULL,
  delegation_id TEXT NOT NULL,
  root_id TEXT NOT NULL,
  runflow_node_id TEXT NOT NULL DEFAULT '',
  session_key TEXT NOT NULL DEFAULT '',
  actor TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'bound',
  revocation_json TEXT NOT NULL DEFAULT '',
  scope_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (task_id, delegation_id)
);
CREATE TABLE IF NOT EXISTS stop_scope_external_jobs (
  job_id TEXT PRIMARY KEY,
  root_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  runflow_node_id TEXT NOT NULL DEFAULT '',
  worker_delegation_id TEXT NOT NULL DEFAULT '',
  resource TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'running',
  fact TEXT NOT NULL DEFAULT '',
  request_id TEXT NOT NULL DEFAULT '',
  stop_scope_id TEXT NOT NULL DEFAULT '',
  stop_reason TEXT NOT NULL DEFAULT '',
  resource_held INTEGER NOT NULL DEFAULT 1,
  confirmed INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_stop_scope_external_task ON stop_scope_external_jobs(task_id, state);
`

// 触发器位于同一个数据库里，条件只引用 stop_scopes / tasks / runflows /
// runflow_nodes 四张必有表；不能引用惰性建表的收件或等待表。
var stopScopeTriggerDDL = []string{
	`CREATE TRIGGER IF NOT EXISTS trg_stop_scope_terminal_task_seal
AFTER UPDATE OF status ON tasks
FOR EACH ROW
WHEN NEW.status IN ('success','cancelled') AND OLD.status NOT IN ('success','cancelled')
BEGIN
  INSERT INTO stop_scopes(scope_id,root_id,task_id,run_id,runflow_node_id,execution_gen,session_key,external_job_id,kind,state,terminal,terminal_status,reason,actor,result_json,created_at,updated_at,confirmed_at)
  VALUES('terminal:'||NEW.id, NEW.root_id, NEW.id, '', '', 0, '', '', 'terminal', 'sealed', 1, NEW.status, 'task_terminal', 'trigger', '{}',
         strftime('%Y-%m-%dT%H:%M:%fZ','now'), strftime('%Y-%m-%dT%H:%M:%fZ','now'), '')
  ON CONFLICT(scope_id) DO UPDATE SET
    state='sealed', terminal=1, terminal_status=excluded.terminal_status, reason=excluded.reason,
    actor=excluded.actor, result_json='{}', confirmed_at='', updated_at=excluded.updated_at
  WHERE stop_scopes.state='reauthorized';
END`,
	`CREATE TRIGGER IF NOT EXISTS trg_stop_scope_run_reauthorize
AFTER UPDATE OF status ON tasks
FOR EACH ROW
WHEN NEW.status='running' AND OLD.status<>'running'
BEGIN
  UPDATE stop_scopes SET state='reauthorized', updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
  WHERE task_id=NEW.id AND terminal=0 AND state IN ('sealed','confirmed') AND kind IN ('stop_run','cancel_node');
END`,
	`CREATE TRIGGER IF NOT EXISTS trg_stop_scope_block_task_running
BEFORE UPDATE OF status ON tasks
FOR EACH ROW
WHEN NEW.status IN ('pending','running')
 AND NOT (NEW.status='pending' AND (OLD.status IN ('paused','waiting_user','queued') OR (OLD.status IN ('pending','running') AND NEW.last_error='终态停止待核实：旧执行或停止决定尚未收口')))
 AND EXISTS (SELECT 1 FROM stop_scopes s WHERE s.task_id=NEW.id AND s.terminal=1 AND s.state IN ('sealed','confirmed'))
BEGIN
  SELECT RAISE(ABORT, 'stop scope sealed: terminal task cannot return to running');
END`,
	`CREATE TRIGGER IF NOT EXISTS trg_stop_scope_block_node_requeue
BEFORE UPDATE OF status ON runflow_nodes
FOR EACH ROW
WHEN NEW.status='pending'
 AND NOT (OLD.status IN ('queued','waiting_user','unknown') OR (OLD.status IN ('pending','running') AND NEW.pending_reason='recovery_required' AND NEW.execution_gen=OLD.execution_gen AND NEW.session_key=OLD.session_key))
 AND EXISTS (
   SELECT 1 FROM stop_scopes s
   WHERE s.task_id=(SELECT task_id FROM runflows WHERE id=NEW.run_id)
     AND s.terminal=1 AND s.state IN ('sealed','confirmed')
 )
BEGIN
  SELECT RAISE(ABORT, 'stop scope sealed: terminal task node cannot be requeued');
END`,
	`CREATE TRIGGER IF NOT EXISTS trg_stop_scope_block_node_restart
BEFORE UPDATE OF status ON runflow_nodes
FOR EACH ROW
WHEN OLD.status IN ('pending','running') AND NEW.status='running'
 AND EXISTS (
   SELECT 1 FROM stop_scopes s
   WHERE s.task_id=(SELECT task_id FROM runflows WHERE id=NEW.run_id)
     AND s.terminal=1 AND s.state IN ('sealed','confirmed')
 )
BEGIN
  SELECT RAISE(ABORT, 'stop scope sealed: terminal task node cannot restart');
END`,
	`CREATE TRIGGER IF NOT EXISTS trg_stop_scope_block_node_insert
BEFORE INSERT ON runflow_nodes
FOR EACH ROW
WHEN NEW.status IN ('pending','running') AND EXISTS (
  SELECT 1 FROM stop_scopes s WHERE s.task_id=(SELECT task_id FROM runflows WHERE id=NEW.run_id)
    AND s.terminal=1 AND s.state IN ('sealed','confirmed')
)
BEGIN
  SELECT RAISE(ABORT, 'stop scope sealed: terminal task node cannot be inserted');
END`,
}

var (
	stopScopeMigrateMu sync.Mutex
	stopScopeSchemaDBs = map[*sql.DB]struct{}{}
)

// A failed older upgrade could leave the v3 trigger installed on a node
// table that has not acquired its diagnostic columns yet. SQLite then rejects
// unrelated ALTER TABLE statements while validating the broken trigger. Only
// remove that unusable trigger; the running and insert guards remain in place.
func prepareStopScopeMigration(db *sql.DB) error {
	var broken bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='trigger' AND name='trg_stop_scope_block_node_requeue') AND (NOT EXISTS(SELECT 1 FROM pragma_table_info('runflow_nodes') WHERE name='pending_reason') OR NOT EXISTS(SELECT 1 FROM pragma_table_info('runflow_nodes') WHERE name='execution_gen'))`).Scan(&broken); err != nil {
		return err
	}
	if broken {
		_, err := db.Exec(`DROP TRIGGER IF EXISTS trg_stop_scope_block_node_requeue`)
		return err
	}
	return nil
}

// A table rebuild drops its attached SQLite triggers; force reinstallation even
// when this database handle had already been initialized before the rebuild.
func invalidateStopScopeSchemaCache(db *sql.DB) {
	stopScopeMigrateMu.Lock()
	delete(stopScopeSchemaDBs, db)
	stopScopeMigrateMu.Unlock()
}

// MigrateStopScopeSchema 幂等创建停止范围账本与调度闸。保留给总迁移入口。
func MigrateStopScopeSchema(db *sql.DB) error {
	if db == nil {
		return errors.New("stop scope schema requires database")
	}
	stopScopeMigrateMu.Lock()
	defer stopScopeMigrateMu.Unlock()
	if _, ok := stopScopeSchemaDBs[db]; ok {
		return nil
	}
	if _, err := db.Exec(stopScopeTablesDDL); err != nil {
		return fmt.Errorf("stop scope schema tables: %w", err)
	}
	// Upgrade published trigger definitions once, in the same transaction as the
	// version marker. CREATE TRIGGER IF NOT EXISTS alone cannot upgrade old DBs.
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS stop_scope_schema_versions (version INTEGER PRIMARY KEY)`); err != nil {
		return err
	}
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM stop_scope_schema_versions`).Scan(&version); err != nil {
		return err
	}
	if version < 4 {
		for _, name := range []string{"trg_stop_scope_task_reauthorize", "trg_stop_scope_block_task_running", "trg_stop_scope_block_node_requeue", "trg_stop_scope_block_node_restart"} {
			if _, err := tx.Exec(`DROP TRIGGER IF EXISTS ` + name); err != nil {
				return err
			}
		}
	}
	// Migration drills retain the historical workflow_* tables. They are not
	// dispatchable by the modern runtime; install the node guards once the
	// modern table and its diagnostic columns actually exist.
	var modernNodes bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='runflows') AND EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='runflow_nodes') AND EXISTS(SELECT 1 FROM pragma_table_info('runflow_nodes') WHERE name='pending_reason') AND EXISTS(SELECT 1 FROM pragma_table_info('runflow_nodes') WHERE name='execution_gen')`).Scan(&modernNodes); err != nil {
		return err
	}
	for i, stmt := range stopScopeTriggerDDL {
		if i >= 3 && !modernNodes {
			continue
		}
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("stop scope schema trigger: %w", err)
		}
	}
	if version < 4 {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO stop_scope_schema_versions(version) VALUES(4)`); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if modernNodes {
		stopScopeSchemaDBs[db] = struct{}{}
	}
	return nil
}

func ensureStopScopeSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return errors.New("stop scope schema requires database")
	}
	_ = ctx
	return MigrateStopScopeSchema(db)
}

func scanStopScope(row interface{ Scan(...any) error }) (StopScope, error) {
	var s StopScope
	var terminal int
	var created, updated, confirmed string
	err := row.Scan(&s.ScopeID, &s.RootID, &s.TaskID, &s.RunID, &s.RunflowNodeID,
		&s.ExecutionGen, &s.SessionKey, &s.ExternalJobID, &s.Kind, &s.State,
		&terminal, &s.TerminalStatus, &s.Reason, &s.Actor, &s.ResultJSON,
		&created, &updated, &confirmed)
	if err != nil {
		return StopScope{}, err
	}
	s.Terminal = terminal != 0
	s.CreatedAt = parseProjectTime(created)
	s.UpdatedAt = parseProjectTime(updated)
	s.ConfirmedAt = parseProjectTime(confirmed)
	return s, nil
}

const stopScopeSelect = `SELECT scope_id,root_id,task_id,run_id,runflow_node_id,execution_gen,
session_key,external_job_id,kind,state,terminal,terminal_status,reason,actor,result_json,
created_at,updated_at,confirmed_at FROM stop_scopes`

func loadStopScope(ctx context.Context, db *sql.DB, scopeID string) (StopScope, error) {
	row := db.QueryRowContext(ctx, stopScopeSelect+` WHERE scope_id=?`, strings.TrimSpace(scopeID))
	s, err := scanStopScope(row)
	if errors.Is(err, sql.ErrNoRows) {
		return StopScope{}, ErrStopScopeNotFound
	}
	return s, err
}

func writeStopScope(ctx context.Context, db *sql.DB, s StopScope) error {
	return writeGuardedScope(ctx, db, s)
}

func persistStopScope(ctx context.Context, db sqlExec, s StopScope) error {
	now := time.Now().UTC()
	if s.CreatedAt.IsZero() {
		s.CreatedAt = now
	}
	if s.UpdatedAt.IsZero() {
		s.UpdatedAt = now
	}
	_, err := db.ExecContext(ctx, `INSERT INTO stop_scopes(
scope_id,root_id,task_id,run_id,runflow_node_id,execution_gen,session_key,external_job_id,
kind,state,terminal,terminal_status,reason,actor,result_json,created_at,updated_at,confirmed_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(scope_id) DO UPDATE SET
 root_id=excluded.root_id, task_id=excluded.task_id, run_id=excluded.run_id,
 runflow_node_id=excluded.runflow_node_id, execution_gen=excluded.execution_gen,
 session_key=excluded.session_key, external_job_id=excluded.external_job_id,
 kind=excluded.kind, state=excluded.state, terminal=excluded.terminal,
 terminal_status=excluded.terminal_status, reason=excluded.reason, actor=excluded.actor,
 result_json=excluded.result_json, updated_at=excluded.updated_at, confirmed_at=excluded.confirmed_at`,
		s.ScopeID, s.RootID, s.TaskID, s.RunID, s.RunflowNodeID, s.ExecutionGen,
		s.SessionKey, s.ExternalJobID, s.Kind, s.State, boolInt(s.Terminal),
		s.TerminalStatus, s.Reason, s.Actor, s.ResultJSON,
		formatProjectTime(s.CreatedAt), formatProjectTime(s.UpdatedAt), formatProjectTime(s.ConfirmedAt))
	if err != nil {
		return fmt.Errorf("stop scope: write %s: %w", s.ScopeID, err)
	}
	return nil
}

func updateStopScopeState(ctx context.Context, db *sql.DB, scopeID, state, resultJSON string, confirmed bool) error {
	now := formatProjectTime(time.Now().UTC())
	confirmedAt := ""
	if confirmed {
		confirmedAt = now
	}
	_, err := db.ExecContext(ctx, `UPDATE stop_scopes SET state=?, result_json=?, updated_at=?, confirmed_at=? WHERE scope_id=?`,
		state, resultJSON, now, confirmedAt, strings.TrimSpace(scopeID))
	return err
}

func stopScopeActiveForTask(ctx context.Context, db *sql.DB, taskID string) ([]StopScope, error) {
	rows, err := db.QueryContext(ctx, stopScopeSelect+` WHERE task_id=? AND state IN ('sealed','confirmed') ORDER BY created_at, scope_id`, strings.TrimSpace(taskID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StopScope
	for rows.Next() {
		s, err := scanStopScope(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
