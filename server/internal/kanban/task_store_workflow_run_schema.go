package kanban

import (
	"database/sql"
	"errors"
	"strings"
)

// runflows / runflow_nodes 的建表、补列与历史重建。2026-11-23 从
// task_store_runflows.go 纯移动拆出（该文件越过 500 行硬线）。这里只放
// 「表长什么样、老库怎么补齐」，读写与冻结守卫仍在原文件。
// 规则：新增列要同时改这里的建表 DDL、DropTaskUnique 的重建语句、原文件的
// ALTER 列表与 scan/INSERT 三处，缺一处老库就会被静默丢列。

// migrateRunflows creates runtime snapshots and RunflowNode attempts in the task-node SQLite DB.
// D14：一个任务可以有多个历史 Run，但至多一个非终态 Run。SQLite 不能原地去掉
// UNIQUE(task_id)，所以先按 sqlite_master 的 DDL 判断旧表，再做标准表重建。
func (s *TaskStore) migrateRunflows() error {
	runs := s.runflowsTable()
	nodes := s.runflowNodesTable()
	if err := s.migrateRunflowsDropTaskUnique(); err != nil {
		return err
	}
	if !s.hasLegacyRunflowSchema() {
		if _, err := s.db.Exec(schemaRunflowsDDL); err != nil {
			return err
		}
	}
	// 存量库补列：CREATE TABLE IF NOT EXISTS 不会给已存在的表加列。顺序固定、
	// 逐列判断，重复启动幂等。列名是常量，不接受外部输入。
	for _, col := range []struct{ table, name, ddl string }{
		{runs, "integration_branch", "TEXT NOT NULL DEFAULT ''"},
		{runs, "triggered_by", "TEXT NOT NULL DEFAULT ''"},
		{runs, "activity_id", "TEXT NOT NULL DEFAULT ''"},
		{runs, "session_key", "TEXT NOT NULL DEFAULT ''"},
		{runs, "holds_used", "INTEGER NOT NULL DEFAULT 0"},
		{runs, "graph_hash", "TEXT NOT NULL DEFAULT ''"},
		// Runflow 改造：Runflow 指向控制面 Workflow 定义。
		{runs, "workflow_id", "TEXT NOT NULL DEFAULT ''"},
		{nodes, "worktree_id", "TEXT NOT NULL DEFAULT ''"},
		{nodes, "worktree_path", "TEXT NOT NULL DEFAULT ''"},
		{nodes, "worktree_branch", "TEXT NOT NULL DEFAULT ''"},
		{nodes, "not_before", "TEXT NOT NULL DEFAULT ''"},
		// Task 9：claim 时冻结的 Connector 能力选择依据（JSON）。
		{nodes, "capability_basis", "TEXT NOT NULL DEFAULT ''"},
		// 输出水位（W3-1，见 turn_watermark.go）：与 task_activities.last_output_at 同源。
		{nodes, "last_output_at", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := s.ensureTableColumn(col.table, col.name, col.ddl); err != nil {
			return err
		}
	}
	return s.backfillRunflowIDs()
}

// backfillRunflowIDs 为遗留 Run 历史补 workflow_id（Runflow 改造 Task 2）：
// version 形如 "wfID:vN"（已发布版本）或 "wfID:draft-rN"（草稿快照），来源
// workflow id 取最后一个冒号段之前的部分；adhoc 版本号没有来源 Workflow，
// 保持为空。幂等：只处理 workflow_id 为空的行，重开不重复改。
func (s *TaskStore) backfillRunflowIDs() error {
	runs := s.runflowsTable()
	rows, err := s.db.Query(`SELECT id, version FROM ` + runs + ` WHERE workflow_id = '' AND version <> ''`)
	if err != nil {
		return err
	}
	type pending struct{ id, workflowID string }
	var updates []pending
	for rows.Next() {
		var id, version string
		if err := rows.Scan(&id, &version); err != nil {
			rows.Close()
			return err
		}
		idx := strings.LastIndex(version, ":")
		if idx <= 0 {
			continue
		}
		suffix := version[idx+1:]
		if !strings.HasPrefix(suffix, "v") && !strings.HasPrefix(suffix, "draft-r") {
			continue
		}
		updates = append(updates, pending{id: id, workflowID: version[:idx]})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, u := range updates {
		if _, err := s.db.Exec(`UPDATE `+runs+` SET workflow_id = ? WHERE id = ?`, u.workflowID, u.id); err != nil {
			return err
		}
	}
	return nil
}

// ensureTableColumn adds a column when the table predates it. Table/column names
// are internal constants; never call this with request-derived strings.
func (s *TaskStore) ensureTableColumn(table, column, ddl string) error {
	rows, err := s.db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == column {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if found {
		return nil
	}
	_, err = s.db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + ddl)
	return err
}

// migrateRunflowsDropTaskUnique rebuilds runflows when it still carries
// the original UNIQUE(task_id). Rows are copied verbatim; only the constraint
// changes, so existing runs and their node history survive.
func (s *TaskStore) migrateRunflowsDropTaskUnique() error {
	runs := s.runflowsTable()
	legacy := "runflows_task_unique_legacy"
	var ddl string
	err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name=?`, runs).Scan(&ddl)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !strings.Contains(ddl, "task_id TEXT NOT NULL UNIQUE") {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	statements := []string{
		`ALTER TABLE ` + runs + ` RENAME TO ` + legacy,
		`CREATE TABLE ` + runs + ` (
 id TEXT PRIMARY KEY, task_id TEXT NOT NULL, version TEXT NOT NULL DEFAULT '',
 revision INTEGER NOT NULL DEFAULT 1, graph_json TEXT NOT NULL,
 node_states_json TEXT NOT NULL DEFAULT '{}', node_outputs_json TEXT NOT NULL DEFAULT '{}',
 selected_routes_json TEXT NOT NULL DEFAULT '{}', loop_state_json TEXT NOT NULL DEFAULT '{}',
 loop_exit_expr_json TEXT NOT NULL DEFAULT '{}', created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 integration_branch TEXT NOT NULL DEFAULT '', triggered_by TEXT NOT NULL DEFAULT '', activity_id TEXT NOT NULL DEFAULT '',
 session_key TEXT NOT NULL DEFAULT '', holds_used INTEGER NOT NULL DEFAULT 0,
 graph_hash TEXT NOT NULL DEFAULT ''
)`,
		`INSERT INTO ` + runs + `(id,task_id,version,revision,graph_json,node_states_json,node_outputs_json,selected_routes_json,loop_state_json,loop_exit_expr_json,created_at,updated_at)
 SELECT id,task_id,version,revision,graph_json,node_states_json,node_outputs_json,selected_routes_json,loop_state_json,loop_exit_expr_json,created_at,updated_at FROM ` + legacy,
		`DROP TABLE ` + legacy,
		`CREATE INDEX IF NOT EXISTS idx_runflows_task ON ` + runs + `(task_id)`,
		`CREATE INDEX IF NOT EXISTS idx_runflows_task_created ON ` + runs + `(task_id,created_at DESC)`,
	}
	for _, statement := range statements {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	return tx.Commit()
}
