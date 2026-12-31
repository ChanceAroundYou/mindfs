package mindfs

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
)

// rebuildRunflowNodesUnique 把 runflow_nodes 收敛到唯一 Node 模型：每个
// (run_id, node_id, loop_path, iteration) 至多一行，不再有 attempt 维度。
//
// 旧库（UNIQUE 含 attempt、行带 attempt / prev_attempt_id）走换表重建：
// 每个唯一键保留 attempt 最大的一行（同 attempt 按 updated_at 降序、再按 id
// 降序取先）—— 那行携带最新会话历史与终态。execution_gen / binding_version
// 原样搬运，迁移不制造代数；gate_waiting 实例键 seq=execution_gen+1 与历史
// attempt=1 的首等键连续（见 RouterEventInstanceKey）。
//
// 新库（schemaRunflowsDDL 无 attempt 列）直接跳过；重建后的列集与约束和
// 「新库 DDL + migrateSchema 补列」逐列一致（见 TestRunflowNodesUniqueSchemaConvergence）。
//
// 有信息可丢时（attempt>1、prev_attempt_id 非空、聚合丢弃的行、目标集之外的
// 残留列）先写 .pre-unique-node 备份，与 harness 列删除同一政策；否则不写，
// 不让每台节点白占一份副本。
const runflowNodesUniqueTable = "runflow_nodes"

const runflowNodesUniqueLegacyTable = "runflow_nodes_attempt_legacy"

const runflowNodesUniqueBackupSuffix = ".pre-unique-node"

// runflowNodesUniqueColumns 是目标列集，顺序与「schemaRunflowsDDL 建表 +
// migrateSchema ALTER 补列」后的新库一致；INSERT 列清单与收敛判据都以它为准。
var runflowNodesUniqueColumns = []string{
	"id", "run_id", "node_id", "loop_path", "iteration",
	"agent", "model", "capability_basis",
	"session_key", "status", "input_json", "output_json",
	"started_at", "finished_at", "created_at", "updated_at",
	"worktree_id", "worktree_path", "worktree_branch",
	"not_before", "last_output_at",
	"binding_version", "execution_gen", "unknown_reason",
}

// runflowNodesUniqueDDL 与 schemaRunflowsDDL 的 runflow_nodes 段同构：去掉
// attempt / prev_attempt_id，UNIQUE 收敛到四键，尾部补上 ALTER 后补的三列。
const runflowNodesUniqueDDL = `CREATE TABLE runflow_nodes (
	id TEXT PRIMARY KEY, run_id TEXT NOT NULL, node_id TEXT NOT NULL, loop_path TEXT NOT NULL DEFAULT '',
	iteration INTEGER NOT NULL DEFAULT 0,
	agent TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '',
	capability_basis TEXT NOT NULL DEFAULT '',
	session_key TEXT NOT NULL DEFAULT '', status TEXT NOT NULL, input_json TEXT NOT NULL DEFAULT '{}',
	output_json TEXT NOT NULL DEFAULT '{}', started_at TEXT NOT NULL DEFAULT '', finished_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
	worktree_id TEXT NOT NULL DEFAULT '', worktree_path TEXT NOT NULL DEFAULT '', worktree_branch TEXT NOT NULL DEFAULT '',
	not_before TEXT NOT NULL DEFAULT '', last_output_at TEXT NOT NULL DEFAULT '',
	binding_version INTEGER NOT NULL DEFAULT 0, execution_gen INTEGER NOT NULL DEFAULT 0,
	unknown_reason TEXT NOT NULL DEFAULT '',
	UNIQUE(run_id,node_id,loop_path,iteration)
)`

func (s *TaskStore) rebuildRunflowNodesUnique() error {
	if s == nil || s.db == nil {
		return errors.New("task store required")
	}
	if !s.hasTable(runflowNodesUniqueTable) {
		return nil
	}
	columns, err := tableColumnNames(s.db, runflowNodesUniqueTable)
	if err != nil {
		return err
	}
	if !hasColumnName(columns, "attempt") {
		// 新库或已重建过：没有 attempt 维度可收敛。
		return nil
	}
	// 旧库可能缺后补的列；先补齐，重建才能原样搬运（mixed 库上 migrateSchema
	// 的补列作用在旧表名上，这里对 runflow_nodes 自行兜底）。
	for _, column := range [][2]string{
		{"capability_basis", "TEXT NOT NULL DEFAULT ''"},
		{"worktree_id", "TEXT NOT NULL DEFAULT ''"},
		{"worktree_path", "TEXT NOT NULL DEFAULT ''"},
		{"worktree_branch", "TEXT NOT NULL DEFAULT ''"},
		{"not_before", "TEXT NOT NULL DEFAULT ''"},
		{"last_output_at", "TEXT NOT NULL DEFAULT ''"},
		{"binding_version", "INTEGER NOT NULL DEFAULT 0"},
		{"execution_gen", "INTEGER NOT NULL DEFAULT 0"},
		{"unknown_reason", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := s.ensureTableColumn(runflowNodesUniqueTable, column[0], column[1]); err != nil {
			return err
		}
	}
	lossy, err := s.runflowNodesUniqueLossy(columns)
	if err != nil {
		return err
	}
	if lossy {
		path, err := taskDBPath(s.root)
		if err != nil {
			return err
		}
		backup := path + runflowNodesUniqueBackupSuffix
		if err := os.Remove(backup); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if _, err := s.db.Exec(`VACUUM INTO ?`, backup); err != nil {
			return fmt.Errorf("backup before runflow_nodes unique rebuild: %w", err)
		}
		log.Printf("[mindfs] runflow_nodes rebuilt to unique-node model; backup at %s", backup)
	} else {
		log.Printf("[mindfs] runflow_nodes rebuilt to unique-node model (no lossy data, no backup written)")
	}
	return s.rebuildRunflowNodesUniqueTx()
}

// runflowNodesUniqueLossy 报告重建会不会丢信息：attempt>1 或 prev_attempt_id
// 非空的行、被聚合丢弃的重复键行、目标列集之外的残留列（如 mixed 库上的
// harness）。全部为否时重建只是删掉恒为 1 的 attempt 列，不写备份。
func (s *TaskStore) runflowNodesUniqueLossy(columns []string) (bool, error) {
	condition := "attempt > 1"
	if hasColumnName(columns, "prev_attempt_id") {
		condition += " OR prev_attempt_id <> ''"
	}
	for _, column := range columns {
		if column == "attempt" || column == "prev_attempt_id" {
			continue
		}
		if !hasColumnName(runflowNodesUniqueColumns, column) {
			return true, nil
		}
	}
	var lossy bool
	err := s.db.QueryRow(fmt.Sprintf(
		`SELECT EXISTS(SELECT 1 FROM %s WHERE %s)
			OR (SELECT COUNT(*) FROM %s) > (SELECT COUNT(*) FROM (SELECT 1 FROM %s GROUP BY run_id, node_id, loop_path, iteration))`,
		runflowNodesUniqueTable, condition, runflowNodesUniqueTable, runflowNodesUniqueTable,
	)).Scan(&lossy)
	return lossy, err
}

func (s *TaskStore) rebuildRunflowNodesUniqueTx() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	columns := strings.Join(runflowNodesUniqueColumns, ", ")
	// 每个唯一键保留 attempt 最大的一行；同 attempt 按 updated_at、id 降序取先，
	// 判定与数据顺序无关。
	keep := `WHERE NOT EXISTS (
		SELECT 1 FROM ` + runflowNodesUniqueLegacyTable + ` AS newer
		WHERE newer.run_id = old.run_id AND newer.node_id = old.node_id
			AND newer.loop_path = old.loop_path AND newer.iteration = old.iteration
			AND (newer.attempt > old.attempt
				OR (newer.attempt = old.attempt AND newer.updated_at > old.updated_at)
				OR (newer.attempt = old.attempt AND newer.updated_at = old.updated_at AND newer.id > old.id))
	)`
	statements := []string{
		// 索引随表走：先摘掉旧索引，重建后再建同名索引。
		`DROP INDEX IF EXISTS idx_runflow_nodes_run`,
		`ALTER TABLE ` + runflowNodesUniqueTable + ` RENAME TO ` + runflowNodesUniqueLegacyTable,
		runflowNodesUniqueDDL,
		fmt.Sprintf(`INSERT INTO runflow_nodes (%s) SELECT %s FROM %s AS old %s`, columns, columns, runflowNodesUniqueLegacyTable, keep),
		`DROP TABLE ` + runflowNodesUniqueLegacyTable,
		`CREATE INDEX IF NOT EXISTS idx_runflow_nodes_run ON runflow_nodes(run_id,created_at)`,
	}
	for _, statement := range statements {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func tableColumnNames(db *sql.DB, table string) ([]string, error) {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func hasColumnName(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
