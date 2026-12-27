package kanban

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/fs"

	_ "modernc.org/sqlite"
)

type TaskStore struct {
	intakeSchemaMu    sync.Mutex
	intakeSchemaReady bool
	planSchemaMu      sync.Mutex
	planSchemaReady   bool
	root              fs.RootInfo
	db                *sql.DB
	now               func() time.Time
	// keepLegacyOutbox 只由 legacy drill 打开：drill 要把旧行分类成报告，
	// 不做破坏性删除。生产路径永远是 false。
	keepLegacyOutbox bool
}

type ListTasksOptions struct {
	Status     string
	TaskID     string
	TaskNumber int
	After      string
	Before     string
	// ArchivedAfter 是「归档状态」的独立水位：只看 archived_at > 它。
	//
	// 必须与 After 分开：归档刻意不推动 updated_at（它既是看板排序键），所以
	// 归档变化只能靠这一条到达增量客户端。混成一个 max 水位会漏掉「先归档、
	// 之后别处又更新」的行 —— 客户端的旧副本就永远停在「完成」列。
	ArchivedAfter string
	Limit         int
	Offset        int
	// ExcludeArchived 给工作台用：归档的任务不在工作台显示（也应该让位给
	// 未归档任务，而不是先占掉 LIMIT 的名额再被滤掉）。
	ExcludeArchived bool
	// ArchivedOnly 给「只查已归档」的列表过滤用，与 ExcludeArchived 对称。
	ArchivedOnly bool
}

func (s *TaskStore) CreateTask(ctx context.Context, task Task, event TaskEvent) (Task, error) {
	return s.createTask(ctx, task, TaskWakeTarget{}, event)
}

func (s *TaskStore) createTask(ctx context.Context, task Task, target TaskWakeTarget, event TaskEvent) (Task, error) {
	created, _, _, err := s.createTaskTracked(ctx, task, target, event, nil)
	return created, err
}

func (s *TaskStore) createTaskTracked(ctx context.Context, task Task, target TaskWakeTarget, event TaskEvent, intake *projectIntakeIdentity) (Task, bool, bool, error) {
	if target.valid() {
		if err := s.ProjectWait().ensure(); err != nil {
			return Task{}, false, false, err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, false, false, err
	}
	defer tx.Rollback()
	if intake != nil {
		existing, complete, err := s.claimProjectIntake(ctx, tx, task, *intake)
		if err != nil {
			return Task{}, false, false, err
		}
		if existing != "" {
			if err = tx.Commit(); err != nil {
				return Task{}, false, false, err
			}
			prior, err := s.GetTask(ctx, existing)
			if err != nil || prior.RootID != task.RootID || prior.ArchivedAt != "" {
				return Task{}, false, false, fmt.Errorf("project intake existing task unavailable")
			}
			return prior, true, complete, nil
		}
	}
	if task.TaskNumber <= 0 {
		// G-ZL：编号按 root 独立取号（设备单库后同库多 root 并存，
		// (root_id, task_number) 唯一索引兜底）。
		var maxNumber int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(task_number), 0) FROM tasks WHERE root_id = ?`, task.RootID).Scan(&maxNumber); err != nil {
			return Task{}, false, false, err
		}
		task.TaskNumber = maxNumber + 1
	}
	if err := insertTask(ctx, tx, task); err != nil {
		return Task{}, false, false, err
	}
	if err := insertTaskEvent(ctx, tx, event); err != nil {
		return Task{}, false, false, err
	}
	if target.valid() {
		if err := s.ProjectWait().registerTaskWake(ctx, tx, task.RootID, task.ID, target, "", task.CreatedAt); err != nil {
			return Task{}, false, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Task{}, false, false, err
	}
	return task, false, false, nil
}

func (s *TaskStore) ListTasks(ctx context.Context, opts ListTasksOptions) ([]Task, error) {
	// G-ZL 设备单库后同库多 root 并存：Store 按构造的 root 钉死过滤，
	// 调用方不再需要（也不能）靠单库物理隔离兜底。
	where := []string{"root_id = ?"}
	args := []any{strings.TrimSpace(s.root.ID)}
	if strings.TrimSpace(opts.Status) != "" {
		where = append(where, "status = ?")
		args = append(args, strings.TrimSpace(opts.Status))
	}
	if id := strings.TrimSpace(opts.TaskID); id != "" {
		where = append(where, "id = ?")
		args = append(args, id)
	}
	if opts.TaskNumber > 0 {
		where = append(where, "task_number = ?")
		args = append(args, opts.TaskNumber)
	}
	// 变化水位两条：任务自身更新与归档状态。同时给定时必须取 OR —— 客户端要的是
	// 「这两件里任一发生于水位之后」的行；AND 起来几乎永远为空。
	after := strings.TrimSpace(opts.After)
	archivedAfter := strings.TrimSpace(opts.ArchivedAfter)
	switch {
	case after != "" && archivedAfter != "":
		where = append(where, "(updated_at > ? OR archived_at > ?)")
		args = append(args, after, archivedAfter)
	case after != "":
		where = append(where, "updated_at > ?")
		args = append(args, after)
	case archivedAfter != "":
		where = append(where, "archived_at > ?")
		args = append(args, archivedAfter)
	}
	if strings.TrimSpace(opts.Before) != "" {
		where = append(where, "updated_at < ?")
		args = append(args, strings.TrimSpace(opts.Before))
	}
	switch {
	case opts.ExcludeArchived:
		where = append(where, "archived_at = ''")
	case opts.ArchivedOnly:
		where = append(where, "archived_at != ''")
	}
	limitClause := ""
	if opts.Limit > 0 {
		limitClause = " LIMIT ?"
		args = append(args, opts.Limit)
		if opts.Offset > 0 {
			limitClause += " OFFSET ?"
			args = append(args, opts.Offset)
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskSelectColumns+` FROM tasks WHERE `+strings.Join(where, " AND ")+` ORDER BY updated_at DESC, created_at DESC, id DESC`+limitClause, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Task{}
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, task)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 角标要另发一次查询：本库 SetMaxOpenConns(1)，必须先关掉这一批 rows
	// 才能再查（defer 留作兜底，Close 可重复调用）。
	if err := rows.Close(); err != nil {
		return nil, err
	}
	s.attachRouterAlerts(ctx, items)
	s.attachCardPrompts(ctx, items)
	s.attachCurrentSessionKeys(ctx, items)
	s.attachTaskExecutionEngines(ctx, items)
	return items, nil
}

func (s *TaskStore) ListTaskDetails(ctx context.Context, opts ListTasksOptions) ([]TaskDetail, error) {
	tasks, err := s.ListTasks(ctx, opts)
	if err != nil {
		return nil, err
	}
	items := make([]TaskDetail, 0, len(tasks))
	for _, task := range tasks {
		events, err := s.ListEvents(ctx, task.ID)
		if err != nil {
			return nil, err
		}
		items = append(items, TaskDetail{Task: task, Events: events})
	}
	return items, nil
}

func (s *TaskStore) GetTask(ctx context.Context, id string) (Task, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+taskSelectColumns+` FROM tasks WHERE id = ?`, strings.TrimSpace(id))
	task, err := scanTask(row)
	if err != nil {
		return task, err
	}
	tasks := []Task{task}
	s.attachRouterAlerts(ctx, tasks)
	s.attachCardPrompts(ctx, tasks)
	s.attachCurrentSessionKeys(ctx, tasks)
	s.attachTaskExecutionEngines(ctx, tasks)
	return tasks[0], nil
}

// TaskIDForMainSession 反查绑定了该会话的任务（main_session_key 匹配）；无则返回空串。
func (s *TaskStore) TaskIDForMainSession(ctx context.Context, sessionKey string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM tasks WHERE main_session_key = ? AND root_id = ? LIMIT 1`,
		strings.TrimSpace(sessionKey), strings.TrimSpace(s.root.ID)).Scan(&id)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return id, err
}

func (s *TaskStore) GetDetail(ctx context.Context, id string) (TaskDetail, error) {
	task, err := s.GetTask(ctx, id)
	if err != nil {
		return TaskDetail{}, err
	}
	events, err := s.ListEvents(ctx, id)
	if err != nil {
		return TaskDetail{}, err
	}
	return TaskDetail{Task: task, Events: events}, nil
}

func (s *TaskStore) ListEvents(ctx context.Context, taskID string) ([]TaskEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, task_id, stage_run_id, type, payload_json, created_at FROM task_events WHERE task_id = ? ORDER BY created_at ASC`, strings.TrimSpace(taskID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []TaskEvent{}
	for rows.Next() {
		event, err := scanTaskEvent(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, event)
	}
	return items, rows.Err()
}

// ErrTaskStatusRetired 在 live 写入尝试落退役任务状态时返回。历史库里遗留的
// paused / waiting_user / fail / queued 只允许经 migrate() 的迁移 SQL 归一，
// 运行时代码不得再写它们。
var ErrTaskStatusRetired = errors.New("task status retired")

// taskStatusAllowed 判定任务状态是否在当前四态词表内（§3.1）。
func taskStatusAllowed(status string) bool {
	switch strings.TrimSpace(status) {
	case StatusPending, StatusRunning, StatusSuccess, StatusCancelled:
		return true
	}
	return false
}

func (s *TaskStore) UpdateTaskStatus(ctx context.Context, taskID, status string, completed bool) error {
	status = strings.TrimSpace(status)
	if !taskStatusAllowed(status) {
		return fmt.Errorf("%w: %q (task statuses are pending/running/success/cancelled)", ErrTaskStatusRetired, status)
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	set := []string{"status = ?", "updated_at = ?"}
	args := []any{status, now}
	if status == StatusRunning {
		set = append(set, "started_at = CASE WHEN started_at = '' THEN ? ELSE started_at END")
		args = append(args, now)
	}
	if completed {
		set = append(set, "completed_at = ?")
		args = append(args, now)
	}
	// 归档只属于终态任务：任何把任务拉回非终态的写入（重开、恢复、新的执行轮）
	// 都必须顺手清掉归档标记，否则卡片会「明明在跑却躺在归档组里」。
	// archive_dismissed_at 一起清：那是针对旧一轮终态的取舍，新一轮开始后自动归档
	// 应该重新按新的完成时间正常生效。
	if !isTerminalStatus(status) {
		set = append(set, "archived_at = ''", "archive_dismissed_at = ''", "completed_at = ''")
	}
	args = append(args, strings.TrimSpace(taskID))
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET `+strings.Join(set, ", ")+` WHERE id = ?`, args...)
	return err
}

// ReopenTask 把终态任务放回「待处理」。只动状态与 completed_at：
// 上一轮的 Run、回复、结果摘要都是证据，重开不该抹掉它们。
//
// 单独的 SQL 而不是复用 UpdateTaskStatus：UpdateTaskStatus 只在目标状态非终态时
// 顺手清 completed_at，调用方仍需自己决定目标状态；ReopenTask 固定回到
// pending（started_at 保留，UI 据此显示「待处理」而非「未开始」），语义更窄。
func (s *TaskStore) ReopenTask(ctx context.Context, taskID string) error {
	now := s.now().UTC().Format(time.RFC3339Nano)
	// archived_at = ''：重开后任务回到活动列，归档标记必须一起清掉（归档只属于终态）。
	// archive_dismissed_at 同理：它约束的是旧一轮终态下的自动归档，重开后重新计。
	_, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET status = ?, completed_at = '', archived_at = '', archive_dismissed_at = '', updated_at = ? WHERE id = ?`,
		StatusPending, now, strings.TrimSpace(taskID))
	return err
}

// UpdateTaskResultSummary 记录最近一轮结算后的可读结果，供看板卡/任务列表展示。
// 与状态写入一样推进 updated_at：结果变了就是任务变了，列表排序也该跟着动。
//
// 截断在这里做，而不是只靠调用方：摘要的四个写入点里有两个曾经直接透传，
// 线上因此长出 9001 字的卡片摘要。落库层自己兜底，新调用方漏了也越不过去。
func (s *TaskStore) UpdateTaskResultSummary(ctx context.Context, taskID, summary string) error {
	now := s.now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET result_summary = ?, updated_at = ? WHERE id = ?`,
		truncateSummary(strings.TrimSpace(summary)), now, strings.TrimSpace(taskID))
	return err
}

// ReplaceTaskResultSummaryIfUnchanged 与 ActivityStore.ReplaceSummaryIfUnchanged
// 同一条口径：异步压缩落地时只改写「还是它读到的那个值」，否则放弃。
// 操作员改写、下一轮结算、暂停完成都必须赢过迟到的压缩结果。
// 与 UpdateTaskResultSummary 同样在这里兜底截断：压缩器回吐的长度不受我们控制。
func (s *TaskStore) ReplaceTaskResultSummaryIfUnchanged(ctx context.Context, taskID, want, summary string) (bool, error) {
	now := s.now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET result_summary = ?, updated_at = ? WHERE id = ? AND result_summary = ?`,
		truncateSummary(summary), now, strings.TrimSpace(taskID), want)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// UpdateTaskLastError 写任务的唯一错误字段（G-WTQ：原 aux_flags.session_error
// 通道折叠进 last_error，其余徽标位随 TaskAuxFlags 退役）。空串 = 清除。
func (s *TaskStore) UpdateTaskLastError(ctx context.Context, taskID, lastError string) error {
	now := s.now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET last_error = ?, updated_at = ? WHERE id = ?`,
		strings.TrimSpace(lastError), now, strings.TrimSpace(taskID))
	return err
}

// ClearSessionRefs 清掉任务指向某个会话的主会话引用。
//
// 会话被删除后必须调它：否则任务仍指向一个不存在的 key，任务面板点进去是空白。
// 归档不走这里 —— 归档的会话还能打开，链接必须留着。
func (s *TaskStore) ClearSessionRefs(ctx context.Context, taskID, sessionKey string) error {
	taskID = strings.TrimSpace(taskID)
	key := strings.TrimSpace(sessionKey)
	if taskID == "" || key == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.now().UTC().Format(time.RFC3339Nano)
	// 有选择地清值：每条绑定可能已经被重绑到新的 session，不能误删别的会话。
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET main_session_key = '', updated_at = ? WHERE id = ? AND main_session_key = ?`,
		now, taskID, key); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE runflows SET session_key = '', updated_at = ? WHERE task_id = ? AND session_key = ?`,
		now, taskID, key); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE runflow_nodes SET session_key = '', updated_at = ? WHERE session_key = ? AND run_id IN (SELECT id FROM runflows WHERE task_id = ?)`,
		now, key, taskID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE node_runs SET session_key = '', updated_at = ? WHERE task_id = ? AND session_key = ?`,
		now, taskID, key); err != nil {
		return err
	}
	// 存量库可能仍有绑定会话的旧表行（node_runs / task_activities）；新运行时
	// 不写它们，这里只把旧绑定一起摘掉，不留指向已删会话的引用。
	if _, err := tx.ExecContext(ctx, `UPDATE task_activities SET session_key = '', updated_at = ? WHERE task_id = ? AND session_key = ?`,
		now, taskID, key); err != nil {
		return err
	}
	// Router 的任务范围绑定与 TaskRelatedSessionKeys 用同一个集合：留一条指向
	// 已删会话的绑定，Router 下次会照着它去复用一个已经不存在的会话。
	if _, err := tx.ExecContext(ctx, `UPDATE router_sessions SET session_key = '', updated_at = ? WHERE scope = ? AND owner_id = ? AND session_key = ?`,
		now, string(RouterScopeTask), taskID, key); err != nil {
		return err
	}
	return tx.Commit()
}

// ClearWorktreeRefs 清掉任务的 worktree 归属。写/清都走 setWorktreeRefs —— 归属
// 只有这一个出口，后台流程的整行 UPDATE 不碰这两格（理由见 updateTaskCore）。
//
// 刻意**不清** worktree_built：「清掉路径」和「没建过树」是两件事。目录被拆掉之后
// 归属要清，但「这个任务开过 worktree」这个事实得留着，否则界面会把一个曾经干过活
// 的目录说成「从没建过」。
func (s *TaskStore) ClearWorktreeRefs(ctx context.Context, taskID string) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil
	}
	return s.setWorktreeRefsKeepBuilt(ctx, taskID, "", "")
}

// DeleteTask 彻底删掉一张任务卡：tasks 行 + 它名下的 stage_runs、task_events
// 与 Router 账本（决策/任务态/会话/事件）。stage_runs 是迁移前的只读证据，
// 任务卡删掉时一并清掉，避免留下没有主人的行。
//
// 只删卡片本身 —— worktree 目录、分支、会话都不是这张卡的一部分，用户要的是
// 「别再堆在板上」，不是「把活删掉」。
//
// 这几张表必须在一个事务里一起消失：留下孤儿 stage_runs / events 只会让
// 「按 task_id 捞出来的证据」指向一个已经不存在的任务。
//
// router_events 尤其不能漏：它的 unique_key 含 task_id，删卡却留行的话，任务
// 用同 ID 重建时第一件事就撞上旧键（InsertEvent 是 ON CONFLICT DO NOTHING），
// 新 Run 的事件永远插不进去，且不报错 —— 账本看起来「这次一条都没有」。
//
// 先 GetTask 是为了沿用「任务不存在」那套错误语义（sql.ErrNoRows），
// 不让一个不存在的 id 静默返回成功。
func (s *TaskStore) DeleteTask(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("task id required")
	}
	if _, err := s.GetTask(ctx, id); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// workflow 的三张表按 run 归属：node_run / run_event 没有 task_id 列，只能先
	// 按 run_id 子查询。子表必须先删，否则删 run 后子行再也找不到归属。
	runOwned := []string{
		`DELETE FROM runflow_events WHERE run_id IN (SELECT id FROM runflows WHERE task_id = ?)`,
		`DELETE FROM runflow_nodes WHERE run_id IN (SELECT id FROM runflows WHERE task_id = ?)`,
		`DELETE FROM runflows WHERE task_id = ?`,
	}
	for _, stmt := range runOwned {
		if _, err := tx.ExecContext(ctx, stmt, id); err != nil {
			return err
		}
	}
	// 任务自有的数据面行。漏一张就会留下指向已删除任务的孤儿（实测删卡后
	// 6 条 task_activities 仍在库里被页面查出来）。
	for _, table := range []string{
		"task_activities",
		"task_acceptance_items",
		"message_queue",
		"node_runs",
		"task_worktrees",
		"task_execution_engines",
		"stage_runs",
		"task_events",
		"router_decisions",
		"router_task_state",
		"router_events",
	} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE task_id = ?`, id); err != nil {
			return err
		}
	}
	// Router 会话按 (scope, owner_id) 主键，不是 task_id 列。
	if _, err := tx.ExecContext(ctx, `DELETE FROM router_sessions WHERE scope = ? AND owner_id = ?`, string(RouterScopeTask), id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tasks WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *TaskStore) UpdateTask(ctx context.Context, task Task) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := updateTaskCore(ctx, tx, task); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *TaskStore) AddEvent(ctx context.Context, event TaskEvent) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO task_events (id, task_id, stage_run_id, type, payload_json, created_at) VALUES (?, ?, '', ?, ?, ?)`, event.ID, event.TaskID, event.Type, event.Payload, event.CreatedAt.UTC().Format(time.RFC3339Nano))
	return err
}

// AddEventOnce 按确定性事件 ID 落一条任务事件：同一条决策重放不会多出一条
// （G-WTQ：系统通知从 task_activities 退役到 task_events 后，原 InsertOrIgnore
// 的去重语义改由这里承担）。返回是否新落了一条。
func (s *TaskStore) AddEventOnce(ctx context.Context, event TaskEvent) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO task_events (id, task_id, stage_run_id, type, payload_json, created_at) VALUES (?, ?, '', ?, ?, ?)`,
		event.ID, event.TaskID, event.Type, event.Payload, event.CreatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return err == nil && n > 0, err
}

var ErrProjectTaskIntakeConflict = errors.New("project intake identity conflicts with prior request")

// projectIntakeIdentity retains no user text in the durable deduplication row.
type projectIntakeIdentity struct {
	key, payload string
	messageID    string
	sequence     int
}

func projectIntakeDigest(v any) string {
	data, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
func newProjectIntakeIdentity(root string, split ProjectTaskSplit, name, body string) projectIntakeIdentity {
	return projectIntakeIdentity{
		key: projectIntakeDigest(struct {
			Root, Message string
			Sequence      int
		}{root, split.MessageID, split.Sequence}),
		payload:   projectIntakeDigest(struct{ Name, Goal, Body string }{strings.TrimSpace(name), strings.TrimSpace(split.Goal), body}),
		messageID: split.MessageID, sequence: split.Sequence,
	}
}
func (s *TaskStore) ensureProjectIntakeSchema(ctx context.Context) error {
	s.intakeSchemaMu.Lock()
	defer s.intakeSchemaMu.Unlock()
	if s.intakeSchemaReady {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS project_task_intakes (root_id TEXT NOT NULL, identity_hash TEXT NOT NULL, payload_hash TEXT NOT NULL, task_id TEXT NOT NULL, completed INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(root_id, identity_hash))`)
	if err == nil {
		s.intakeSchemaReady = true
	}
	return err
}

// claimProjectIntake runs before task insertion in the same write transaction.
// Old creation events have no immutable original name and disappear on deletion;
// only surviving unambiguous events can be conservatively recovered.
func (s *TaskStore) claimProjectIntake(ctx context.Context, tx *sql.Tx, task Task, id projectIntakeIdentity) (string, bool, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO project_task_intakes(root_id,identity_hash,payload_hash,task_id,completed) VALUES(?,?,?,?,0) ON CONFLICT(root_id,identity_hash) DO NOTHING`, task.RootID, id.key, id.payload, task.ID)
	if err != nil {
		return "", false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", false, err
	}
	if n == 0 {
		var hash, prior string
		var completed bool
		if err = tx.QueryRowContext(ctx, `SELECT payload_hash,task_id,completed FROM project_task_intakes WHERE root_id=? AND identity_hash=?`, task.RootID, id.key).Scan(&hash, &prior, &completed); err != nil {
			return "", false, err
		}
		if hash != id.payload {
			return "", false, ErrProjectTaskIntakeConflict
		}
		return prior, completed, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.name,e.payload_json FROM task_events e JOIN tasks t ON t.id=e.task_id WHERE t.root_id=? AND e.type='task_created' AND json_valid(e.payload_json) AND json_extract(e.payload_json,'$.project_split.message_id')=? AND json_extract(e.payload_json,'$.project_split.sequence')=?`, task.RootID, id.messageID, id.sequence)
	if err != nil {
		return "", false, err
	}
	var prior, name, raw string
	count := 0
	for rows.Next() {
		if err = rows.Scan(&prior, &name, &raw); err != nil {
			rows.Close()
			return "", false, err
		}
		count++
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return "", false, err
	}
	rows.Close()
	if count > 1 {
		return "", false, errors.New("ambiguous legacy project intake")
	}
	if count == 0 {
		return "", false, nil
	}
	var original struct {
		Input string           `json:"input"`
		Split ProjectTaskSplit `json:"project_split"`
	}
	if json.Unmarshal([]byte(raw), &original) != nil || newProjectIntakeIdentity(task.RootID, original.Split, name, original.Input).payload != id.payload {
		return "", false, ErrProjectTaskIntakeConflict
	}
	if _, err = tx.ExecContext(ctx, `UPDATE project_task_intakes SET task_id=? WHERE root_id=? AND identity_hash=?`, prior, task.RootID, id.key); err != nil {
		return "", false, err
	}
	return prior, false, nil
}
