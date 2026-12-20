package kanban

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	configpkg "mindfs/server/internal/config"
	"mindfs/server/internal/fs"

	_ "modernc.org/sqlite"
)

// TestTaskDBDirEnv 仅供测试与诊断使用：设置后任务库落在该目录之下、按 root
// 路径散列分子目录——同 root ID 的测试用例互不串数据。生产进程不设置它。
const TestTaskDBDirEnv = "MINDFS_TASK_DB_DIR"

// taskDBPath 解析任务库文件。G-ZL 设备单库（link 已废除）：生产只认设备配置
// 目录（~/.config/mindfs/task-kanban.db，Windows 为 %AppData%\mindfs）下的
// 固定一个文件，每节点一份、全部 root 共库、按 root_id 隔离。项目根下的
// legacy tasks/task-kanban.db 与 .link 链接文件一律忽略——数据在废除 link
// 机制前已由一次性迁移工具合并进设备库，残留文件只是尸体：不读、不写、不删。
func taskDBPath(root fs.RootInfo) (string, error) {
	if dir := os.Getenv(TestTaskDBDirEnv); dir != "" {
		return filepath.Join(dir, "task-kanban-"+taskDBRootKey(root), "task-kanban.db"), nil
	}
	dir, err := configpkg.MindFSConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "task-kanban.db"), nil
}

// taskDBRootKey 只在测试覆盖模式下使用：按 root 路径散列分库，避免同 root ID
// 的用例共享一个文件。哈希只需防碰撞，生产路径不走这个分支。
func taskDBRootKey(root fs.RootInfo) string {
	sum := sha256.Sum256([]byte(root.RootPath))
	return hex.EncodeToString(sum[:8])
}

// TestDBTemplateEnv 仅测试使用：设置后 NewTaskStore 在目标库尚不存在时，先从一个
// 已由真实迁移生成的空库模板复制一份，省掉每个用例重跑整套 DDL 的 fsync 开销。
// 生产环境不设置该变量，行为完全不变。
const TestDBTemplateEnv = "MINDFS_KANBAN_TEMPLATE_DB"

// seedTaskDBFromTemplate 只在目标不存在时复制模板。已存在的库（重开、存量库、
// 迁移专测预置的旧库）一律不覆盖 —— 新建的空库不可能带存量数据，因此跳过的只是
// 「建空 schema」，不会改变任何迁移语义。
func seedTaskDBFromTemplate(dst, tpl string) error {
	if _, err := os.Stat(dst); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	data, err := os.ReadFile(tpl)
	if err != nil {
		return fmt.Errorf("read kanban test db template %q: %w", tpl, err)
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		return fmt.Errorf("seed kanban test db %q: %w", dst, err)
	}
	return nil
}

// scheduler_admitted 已退役（本模型无调度器），不再读也不再写；
// 列保留在表里不做破坏性迁移，恒为默认值。
const taskSelectColumns = "id, task_number, root_id, task_template_id, task_template_name, template_snapshot_json, create_worktree, worktree_branch_mode, worktree_branch, current_stage_index, status, main_session_key, result_summary, worktree_root_id, worktree_path, worktree_built, aux_ask_user_waiting, aux_has_plan, aux_has_todos, aux_has_task, aux_session_error, labels_json, created_at, updated_at, completed_at, name, task_stages_json, task_type, archived_at, started_at, last_error"

func NewTaskStore(root fs.RootInfo) (*TaskStore, error) {
	path, err := taskDBPath(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if tpl := os.Getenv(TestDBTemplateEnv); tpl != "" {
		if err := seedTaskDBFromTemplate(path, tpl); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", taskDBDSN(path))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	store := &TaskStore{root: root, db: db, now: time.Now}
	if err := store.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
}

// taskDBDSN 让每条连接都带 busy_timeout：并发查询/迁移撞上写锁时排队等，
// 而不是立刻返回 database is locked。journal_mode 不放 DSN —— SQLite 切换
// journal 模式不经过 busy handler，那一小段由 enableWAL 自己退避重试。
func taskDBDSN(path string) string {
	if strings.Contains(path, "?") {
		// 路径里的 ? 会被现代驱动当查询串拆开；直接拒绝比连到另一个文件好。
		return path
	}
	return path + "?_pragma=busy_timeout(5000)"
}

func (s *TaskStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// enableWAL 把任务库切到 WAL：读查询不再阻塞写事务，多进程（服务 + 诊断脚本）
// 并发时也不至于一撞写锁就 database is locked。journal_mode 切换不经过 busy
// handler，所以这里自己退避重试（与 controlsync 迁移同一范式）。
func (s *TaskStore) enableWAL() error {
	const attempts = 60
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		var mode string
		err = s.db.QueryRow(`PRAGMA journal_mode=WAL`).Scan(&mode)
		if err == nil {
			if !strings.EqualFold(mode, "wal") {
				return fmt.Errorf("kanban: journal_mode=%s, want wal", mode)
			}
			return nil
		}
		if !isTaskDBBusy(err) {
			return fmt.Errorf("kanban: enable wal: %w", err)
		}
		time.Sleep(25 * time.Millisecond)
	}
	return fmt.Errorf("kanban: enable wal: %w", err)
}

func isTaskDBBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "SQLITE_BUSY") ||
		strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked")
}

func (s *TaskStore) migrate() error {
	if err := s.enableWAL(); err != nil {
		return err
	}
	if err := s.migrateSchema(); err != nil {
		return err
	}
	// 历史阶段任务 → conversation + 内联 Runflow。必须在所有相关表建好之后跑。
	// 转换失败只记录、不阻断启动：事务已回滚，任务仍可按旧模型读，下一次启动会再试。
	// 成功时由转换器自己把结果追加到库同目录的 migration log。
	if stats, convErr := ConvertStagesToConversation(context.Background(), s.db, StageConversionOptions{}); convErr != nil {
		log.Printf("[kanban/migrate] stages->conversation skipped: %v", convErr)
	} else if stats.TasksConverted > 0 {
		log.Printf("[kanban/migrate] stages->conversation converted=%d activities=%d runs=%d node_runs=%d",
			stats.TasksConverted, stats.ActivitiesCreated, stats.RunsCreated, stats.RunflowNodesCreated)
	}
	return nil
}

// MigrateTaskSchema 只跑 schema 迁移，不执行历史数据转换。独立转换脚本用它
// 保证目标库具备 activities/engines/run 表，再把转换结果单独汇报给调用者。
func MigrateTaskSchema(db *sql.DB) error {
	if db == nil {
		return sql.ErrConnDone
	}
	store := &TaskStore{db: db, now: time.Now}
	return store.migrateSchema()
}

// dropColumnIfPresent 删掉一个已退役的列（G-WTN 的 harness 退役）。
//
// 删列不可逆，所以只要列里还有非空值，动手前先在库旁边留一份 VACUUM INTO 快照
// （持久盘、跟库同目录）。列全空时不写快照：没有信息可丢，也不该让每台节点白占
// 一份几十 MB 的副本 —— 本机上这两列实测都是空的。
// 新库根本没有这一列，直接跳过。
func (s *TaskStore) dropColumnIfPresent(table, column, backupSuffix string) error {
	var present int
	if err := s.db.QueryRow(
		fmt.Sprintf(`SELECT COUNT(*) FROM pragma_table_info(%q) WHERE name = %q`, table, column),
	).Scan(&present); err != nil {
		return err
	}
	if present == 0 {
		return nil
	}
	var nonEmpty int
	if err := s.db.QueryRow(
		fmt.Sprintf(`SELECT COUNT(*) FROM %q WHERE %q <> ''`, table, column),
	).Scan(&nonEmpty); err != nil {
		return err
	}
	backup := ""
	if nonEmpty > 0 {
		path, err := taskDBPath(s.root)
		if err != nil {
			return err
		}
		backup = path + backupSuffix
		if err := os.Remove(backup); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if _, err := s.db.Exec(`VACUUM INTO ?`, backup); err != nil {
			return fmt.Errorf("backup before dropping %s.%s: %w", table, column, err)
		}
	}
	if _, err := s.db.Exec(fmt.Sprintf(`ALTER TABLE %q DROP COLUMN %q`, table, column)); err != nil &&
		!strings.Contains(strings.ToLower(err.Error()), "no such column") {
		return err
	}
	if backup == "" {
		log.Printf("[kanban] %s.%s column dropped (all values empty, no backup written)", table, column)
	} else {
		log.Printf("[kanban] %s.%s column dropped (%d rows carried values); backup at %s", table, column, nonEmpty, backup)
	}
	return nil
}

// dropRunflowNodeHarness 删掉运行节点表的 harness：它和 agent 永远指同一个值。
func (s *TaskStore) dropRunflowNodeHarness() error {
	return s.dropColumnIfPresent(s.runflowNodesTable(), "harness", ".pre-harness-drop")
}

// dropRouterEventHarness 删掉 router_events.harness（G-WTN 的第二半）。
// 节点行退役 harness 后不再回填事件行，新行一律空，这一列只剩历史包袱。
func (s *TaskStore) dropRouterEventHarness() error {
	return s.dropColumnIfPresent("router_events", "harness", ".pre-event-harness-drop")
}

func (s *TaskStore) migrateSchema() error {
	if err := ensureSchemaMigrations(s.db); err != nil {
		return err
	}
	if _, err := s.db.Exec(schemaTasksDDL); err != nil {
		return err
	}
	legacyRunflowTables := s.hasTable("workflow_runs") || s.hasTable("workflow_node_runs")
	// Execute workflow runs DDL before Park DDL (Park references runflow_nodes)
	if !legacyRunflowTables {
		if _, err := s.db.Exec(schemaRunflowsDDL); err != nil {
			return err
		}
	}
	// G-WTL: workflow_workers / workflow_worker_queue / probe_backoff_state 的建表
	// 已随死代码删除（2026-12-17）。存量库里的这三张表留着不动，新库不再建。
	// workflow_node_parks 仍建表：它的读写方只剩 GetNodePark/MarkNodeParkAnswered。
	if _, err := s.db.Exec(schemaWorkflowNodeParksDDL); err != nil {
		return err
	}
	// G-WTN: runflow_nodes.harness 退役 —— 它和 agent 永远指同一个值。
	if err := s.dropRunflowNodeHarness(); err != nil {
		return err
	}
	nodesTable := s.runflowNodesTable()
	if _, err := s.db.Exec(`ALTER TABLE ` + nodesTable + ` ADD COLUMN binding_version INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	if _, err := s.db.Exec(`ALTER TABLE ` + nodesTable + ` ADD COLUMN execution_gen INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	// G-WSZ: Add unknown_reason column for narrowed unknown semantics
	if _, err := s.db.Exec(`ALTER TABLE ` + nodesTable + ` ADD COLUMN unknown_reason TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	if _, err := s.db.Exec(`ALTER TABLE tasks ADD COLUMN create_worktree INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	if _, err := s.db.Exec(`ALTER TABLE tasks ADD COLUMN worktree_branch_mode TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	if _, err := s.db.Exec(`ALTER TABLE tasks ADD COLUMN worktree_branch TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	if _, err := s.db.Exec(`ALTER TABLE tasks ADD COLUMN task_number INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	if _, err := s.db.Exec(`ALTER TABLE tasks ADD COLUMN aux_ask_user_waiting INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	if _, err := s.db.Exec(`ALTER TABLE tasks ADD COLUMN aux_has_plan INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	if _, err := s.db.Exec(`ALTER TABLE tasks ADD COLUMN aux_has_todos INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	if _, err := s.db.Exec(`ALTER TABLE tasks ADD COLUMN aux_has_task INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	if _, err := s.db.Exec(`ALTER TABLE tasks ADD COLUMN aux_session_error TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	// 任务命名与任务自有流水（阶段快照）；存在任务身上的 stage 定义不再回查模板。
	if _, err := s.db.Exec(`ALTER TABLE tasks ADD COLUMN name TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	if _, err := s.db.Exec(`ALTER TABLE tasks ADD COLUMN task_stages_json TEXT NOT NULL DEFAULT '[]'`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	// task_type：存量行默认 stage（下一步的一次性转换会把它改成 conversation），
	// 新建任务由 insertTask 显式写 conversation。默认值必须是 stage，否则存量行
	// 会被标成已转换、永远不进迁移。
	if _, err := s.db.Exec(`ALTER TABLE tasks ADD COLUMN task_type TEXT NOT NULL DEFAULT 'stage'`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	for _, ddl := range []string{
		`ALTER TABLE tasks ADD COLUMN started_at TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE tasks ADD COLUMN last_error TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := s.db.Exec(ddl); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
			return err
		}
	}
	// result_summary：最近一轮结算后的可读结果（2026-11-17 加）。看板卡片靠它
	// 显示「任务做到了什么」；存量留空，卡片自然不渲染结果块。
	if _, err := s.db.Exec(`ALTER TABLE tasks ADD COLUMN result_summary TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	// archived_at：任务归档标记（2026-11-19 加，#86 看板归档）。非空 = 从工作台
	// 隐藏、留在看板「已结束 → 归档」子组。存量一律空（read as 未归档，零回归）。
	// 只增列；取消归档只清这一列，不删任何会话或 JSONL。
	if _, err := s.db.Exec(`ALTER TABLE tasks ADD COLUMN archived_at TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	// archive_dismissed_at：用户手动「取消归档」的留痕（2026-11-19 加，#86）。
	//
	// 自动归档的判据是「archived_at 空 + 时间戳够老」，而取消归档只清 archived_at、
	// 时间戳按设计不动 —— 没有这一列的话，用户点完取消归档，下一拍扫描会把同一张卡
	// 再收起来（「取消归档只维持一小时」）。非空 = 这张卡用户明确要留在板上，自动
	// 归档不再碰它；显式归档或任务回到非终态时清空，语义重新跟随状态。
	if _, err := s.db.Exec(`ALTER TABLE tasks ADD COLUMN archive_dismissed_at TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	// worktree_built：这个任务**曾经建过** worktree（2026-10-01 加）。
	//
	// 为什么需要这一列：worktree_path 被清空有两种完全不同的原因，而它们对用户
	// 意味着相反的事 ——
	//   「还没建」  ：首段还是 user 段，路径本来就该是空的，不是问题；
	//   「建过、被清」：路径记录丢了，但那个目录可能还在、还在被人用。
	// 前端只看到「路径为空」一律渲染成「已收尾」，于是第二种会被说成「活已经并回
	// 主干了」—— 2026-10-01 实测就是一个仍在使用的 worktree 被标成了已收尾。
	//
	// 存量数据一律补 0（读作「没建过」，与今天的行为一致，零回归）：判据宁保守，
	// 也不要把没证据的任务说成收过尾。
	if _, err := s.db.Exec(`ALTER TABLE tasks ADD COLUMN worktree_built INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	// 存量回填：凡是**当前**还带着 worktree 路径的行，一定建过树。这一步只让新列
	// 对现存活着的 worktree 立刻可用，其余保持 0。
	if _, err := s.db.Exec(`UPDATE tasks SET worktree_built = 1 WHERE create_worktree = 1 AND TRIM(worktree_path) != ''`); err != nil {
		return err
	}
	// 旧数据：颓废状态归入新模型（queued→pending）。
	if _, err := s.db.Exec(`UPDATE tasks SET status = 'pending' WHERE status = 'queued'`); err != nil {
		return err
	}
	if err := s.backfillTaskNumbers(); err != nil {
		return err
	}
	if err := recordSchemaMigration(s.db, schemaStepTasks); err != nil {
		return err
	}
	if err := s.migrateComments(); err != nil {
		return err
	}
	if err := recordSchemaMigration(s.db, schemaStepComments); err != nil {
		return err
	}
	// 对话式任务模型（Phase 2）：在既有 task_activities 表上补齐
	// root_id/status/summary/session_key/updated_at 与查询索引。
	// 实现见 activity_store.go 的 migrateTaskActivities。
	if err := migrateTaskActivities(s.db); err != nil {
		return err
	}
	if err := recordSchemaMigration(s.db, schemaStepActivities); err != nil {
		return err
	}
	// Task Router 台账（Plan 2026-11-14）：三张表 + 决策索引。旧库升级后为空，
	// mode=off 的节点永远不会写入。
	if err := migrateRouterTables(s.db); err != nil {
		return err
	}
	if err := recordSchemaMigration(s.db, schemaStepRouter); err != nil {
		return err
	}
	// Router 生命周期事件账本（Plan 2026-11-18，R1 T5）。与上面三张表同一口径：
	// 建表只在这里，不在第一次 InsertEvent 的惰性路径上——启动对账会先读表。
	if err := migrateRouterEventTable(s.db); err != nil {
		return err
	}
	// G-WTN 第二半：router_events.harness 退役。必须排在上面建表之后 ——
	// DROP COLUMN 只对已存在的表有意义。
	if err := s.dropRouterEventHarness(); err != nil {
		return err
	}
	if err := recordSchemaMigration(s.db, schemaStepRouterEvents); err != nil {
		return err
	}
	// WP-04 多 worktree 注册表：建表接线显式在此（与 migrateComments 同一口径），
	// 不在任何运行时路径上懒建表。实现见 worktree_registry.go。
	if err := s.migrateWorktreeRegistry(); err != nil {
		return err
	}
	if err := recordSchemaMigration(s.db, schemaStepWorktrees); err != nil {
		return err
	}
	// 任务执行引擎绑定（legacy / workflow）。存量任务没有行 = legacy，零回填。
	// 实现见 service_engine.go。
	if err := s.migrateTaskEngines(); err != nil {
		return err
	}
	if err := recordSchemaMigration(s.db, schemaStepTaskEngines); err != nil {
		return err
	}
	if err := s.migrateRunflows(); err != nil {
		return err
	}
	if err := recordSchemaMigration(s.db, schemaStepRunflows); err != nil {
		return err
	}
	// D13 append-only run ledger。必须在 runflows 之后建（run 行先存在），
	// 与投影同库；旧库升级只建新表，不改存量行。
	if err := s.migrateRunflowEvents(); err != nil {
		return err
	}
	if err := recordSchemaMigration(s.db, schemaStepRunflowEvents); err != nil {
		return err
	}
	if _, err := s.db.Exec(messageQueueDDL); err != nil {
		return fmt.Errorf("create message queue: %w", err)
	}
	if err := recordSchemaMigration(s.db, schemaStepMessageQueue); err != nil {
		return err
	}
	if _, err := s.db.Exec(pendingAsksDDL); err != nil {
		return fmt.Errorf("create pending asks: %w", err)
	}
	return recordSchemaMigration(s.db, schemaStepPendingAsks)
}

func (s *TaskStore) backfillTaskNumbers() error {
	// G-ZL：回填按 root 独立取号——单库多 root 时全表 MAX 会把另一 root 的
	// 进度算进来甚至撞唯一索引。只处理本 Store 的 root（存量单库等价旧行为）。
	rootID := strings.TrimSpace(s.root.ID)
	rows, err := s.db.Query(`SELECT id FROM tasks WHERE task_number = 0 AND root_id = ? ORDER BY created_at ASC`, rootID)
	if err != nil {
		return err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	var maxNumber int
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(task_number), 0) FROM tasks WHERE root_id = ?`, rootID).Scan(&maxNumber); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		maxNumber++
		if _, err := tx.Exec(`UPDATE tasks SET task_number = ? WHERE id = ?`, maxNumber, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
