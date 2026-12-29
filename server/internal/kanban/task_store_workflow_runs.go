package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrRunflowNotFound = errors.New("workflow run not found on this task node")

// CreateRunflowFromWorkflow 从控制面 Workflow 快照出一个新 Runflow：
// 深拷贝图、Revision 从 1 起、不继承任何旧 Run 的完成状态、RunflowNode、会话或
// Worktree 绑定。Runflow 与 Workflow 从此各自独立演化（Runflow 编辑不回流定义）。
func (s *TaskStore) CreateRunflowFromWorkflow(ctx context.Context, taskID string, wf Workflow) (*Runflow, error) {
	if strings.TrimSpace(taskID) == "" {
		return nil, errors.New("task id required")
	}
	if strings.TrimSpace(wf.ID) == "" {
		return nil, errors.New("workflow id required")
	}
	run := &Runflow{
		ID:         newRunID(),
		TaskID:     taskID,
		WorkflowID: wf.ID,
		Revision:   1,
		Graph:      cloneGraph(wf.Graph),
	}
	if err := s.CreateRunflowAndSetEngine(ctx, run); err != nil {
		return nil, err
	}
	return run, nil
}

func (s *TaskStore) CreateRunflowAndSetEngine(ctx context.Context, run *Runflow) error {
	if run == nil || strings.TrimSpace(run.ID) == "" || strings.TrimSpace(run.TaskID) == "" {
		return errors.New("workflow run id and task id required")
	}
	if err := ValidateWorkflowDefinition(run.Graph); err != nil {
		return err
	}
	run.GraphHash = WorkflowGraphHash(run.Graph)
	if run.NodeStates == nil {
		run.NodeStates = map[string]string{}
	}
	if run.NodeOutputs == nil {
		run.NodeOutputs = map[string]map[string]any{}
	}
	if run.SelectedRoutes == nil {
		run.SelectedRoutes = map[string]string{}
	}
	if run.LoopState == nil {
		run.LoopState = map[string]*LoopState{}
	}
	if run.LoopExitExpr == nil {
		run.LoopExitExpr = map[string]string{}
	}
	graph, err := marshalWorkflowJSON(run.Graph)
	if err != nil {
		return err
	}
	routes, err := marshalWorkflowJSON(run.SelectedRoutes)
	if err != nil {
		return err
	}
	loops, err := marshalWorkflowJSON(run.LoopState)
	if err != nil {
		return err
	}
	exits, err := marshalWorkflowJSON(run.LoopExitExpr)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// 先写 Run 行取得写锁，再读引擎绑定：并发启动时后到事务在此排队，
	// 直到先到者提交，绑定检查才能看到对方的 Run——「每任务至多一个活跃
	// Runflow」因此是事务性保证，而不只是检查后写入。检查失败时回滚丢弃本行。
	_, err = tx.ExecContext(ctx, `INSERT INTO runflows(id,task_id,version,revision,graph_json,selected_routes_json,loop_state_json,loop_exit_expr_json,created_at,updated_at,integration_branch,triggered_by,activity_id,session_key,holds_used,graph_hash,workflow_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, run.ID, run.TaskID, run.Version, run.Revision, graph, routes, loops, exits, now, now, strings.TrimSpace(run.IntegrationBranch), strings.TrimSpace(run.TriggeredBy), strings.TrimSpace(run.ActivityID), strings.TrimSpace(run.SessionKey), run.HoldsUsed, run.GraphHash, strings.TrimSpace(run.WorkflowID))
	if err != nil {
		return err
	}
	var engine, boundRunID string
	err = tx.QueryRowContext(ctx, `SELECT engine, runflow_id FROM task_execution_engines WHERE task_id=?`, run.TaskID).Scan(&engine, &boundRunID)
	if ctx.Value(ordinaryLaunchKey{}) != nil && err == nil {
		return errors.New("ordinary launch cannot replace an existing engine")
	}
	if err == nil && engine == EngineWorkflow {
		// D14：历史 Run 可以并存，但绑定中的 Run 必须已结束（投影终态，或每个
		// 节点都已终态而任务头仍保持待处理），否则同一任务会同时推进两条活运行。
		// 绑定悬空（run 行不存在）时 fail closed。
		// 例外：一次性迁移生成的 legacy_import Run 只是审计快照，不是活运行；
		// 否则一条 waiting_user 的历史任务会永久挡住用户的新留言。
		bound, berr := scanRunflow(tx.QueryRowContext(ctx, `SELECT `+runflowColumns+` FROM runflows WHERE id=?`, boundRunID))
		if berr != nil {
			return fmt.Errorf("task %s has workflow engine bound to unreadable run %q: %w", run.TaskID, boundRunID, berr)
		}
		if !runProjectionSettled(bound) && !runflowEnded(bound) && bound.TriggeredBy != WorkflowTriggeredByLegacyImport {
			return ErrTaskAlreadyWorkflow
		}
		if ctx.Value(projectRunStartFactKey{}) != nil {
			if err := guardProjectRunRestartTx(ctx, tx, bound, run, true); err != nil {
				return err
			}
		}
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO task_execution_engines(task_id,engine,runflow_id,updated_at) VALUES(?,?,?,?) ON CONFLICT(task_id) DO UPDATE SET engine=excluded.engine,runflow_id=excluded.runflow_id,updated_at=excluded.updated_at`, run.TaskID, EngineWorkflow, run.ID, now)
	if err != nil {
		return err
	}
	if err := saveNodeFacts(ctx, tx, run, now); err != nil {
		return err
	}
	if fact, ok := ctx.Value(ordinaryLaunchKey{}).(*ordinaryLaunch); ok {
		if err := commitOrdinaryLaunch(ctx, tx, run, fact); err != nil {
			return err
		}
		if err := s.reserveOrdinaryPermit(ctx, tx, run.TaskID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const runflowColumns = `id,task_id,version,revision,graph_json,` + nodeFactColumns + `,selected_routes_json,loop_state_json,loop_exit_expr_json,created_at,updated_at,integration_branch,triggered_by,activity_id,session_key,holds_used,graph_hash,workflow_id`

func scanRunflow(row interface{ Scan(...any) error }) (*Runflow, error) {
	var r Runflow
	var graph, states, outputs, routes, loops, exits, created, updated string
	if err := row.Scan(&r.ID, &r.TaskID, &r.Version, &r.Revision, &graph, &states, &outputs, &routes, &loops, &exits, &created, &updated, &r.IntegrationBranch, &r.TriggeredBy, &r.ActivityID, &r.SessionKey, &r.HoldsUsed, &r.GraphHash, &r.WorkflowID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrRunflowNotFound
		}
		return nil, err
	}
	var err error
	if r.Graph, err = unmarshalWorkflowJSON[WorkflowDefinition](graph); err != nil {
		return nil, fmt.Errorf("decode workflow graph: %w", err)
	}
	if r.NodeStates, err = unmarshalWorkflowJSON[map[string]string](states); err != nil {
		return nil, err
	}
	if r.NodeOutputs, err = unmarshalWorkflowJSON[map[string]map[string]any](outputs); err != nil {
		return nil, err
	}
	if r.SelectedRoutes, err = unmarshalWorkflowJSON[map[string]string](routes); err != nil {
		return nil, err
	}
	if r.LoopState, err = unmarshalWorkflowJSON[map[string]*LoopState](loops); err != nil {
		return nil, err
	}
	if r.LoopExitExpr, err = unmarshalWorkflowJSON[map[string]string](exits); err != nil {
		return nil, err
	}
	if r.GraphHash == "" {
		// 旧库没有指纹：按当前图补算到内存；下一次保存会把值写回列。
		r.GraphHash = WorkflowGraphHash(r.Graph)
	}
	r.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	r.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	r.snapshotFacts()
	return &r, nil
}

// RunflowForTask returns the task's current run: the engine binding when it
// points at a workflow run, otherwise the most recently created run. With D14 a
// task may own terminal history, so "first row for task" is no longer defined.
func (s *TaskStore) RunflowForTask(ctx context.Context, taskID string) (*Runflow, error) {
	engine, err := taskEngineOf(ctx, s.db, taskID)
	if err != nil {
		return nil, err
	}
	if engine.Engine == EngineWorkflow && strings.TrimSpace(engine.RunflowID) != "" {
		return s.RunflowByID(ctx, engine.RunflowID)
	}
	return scanRunflow(s.db.QueryRowContext(ctx, `SELECT `+runflowColumns+` FROM runflows WHERE task_id=? ORDER BY created_at DESC,rowid DESC LIMIT 1`, taskID))
}

// BoundRunflowID 返回任务显式绑定的 Run id；没有绑定返回空串。
// 用来区分「直连任务本来就没有 Run」和「绑定过但 Run 丢了」——两者在
// RunflowForTask 里都表现为 ErrRunflowNotFound。
func (s *TaskStore) BoundRunflowID(ctx context.Context, taskID string) (string, error) {
	engine, err := taskEngineOf(ctx, s.db, taskID)
	if err != nil {
		return "", err
	}
	if engine.Engine != EngineWorkflow {
		return "", nil
	}
	return strings.TrimSpace(engine.RunflowID), nil
}

// ListRunflowsForTask returns the task's run history, newest first.
func (s *TaskStore) ListRunflowsForTask(ctx context.Context, taskID string) ([]*Runflow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+runflowColumns+` FROM runflows WHERE task_id=? ORDER BY created_at DESC,rowid DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Runflow
	for rows.Next() {
		run, err := scanRunflow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}
func (s *TaskStore) RunflowByID(ctx context.Context, runID string) (*Runflow, error) {
	return scanRunflow(s.db.QueryRowContext(ctx, `SELECT `+runflowColumns+` FROM runflows WHERE id=?`, runID))
}

// RunflowSessionKey 读这一轮 Run 已经绑定的共享会话，没绑定返回空串。
func (s *TaskStore) RunflowSessionKey(ctx context.Context, runID string) (string, error) {
	var key string
	if err := s.db.QueryRowContext(ctx, `SELECT session_key FROM runflows WHERE id=?`, strings.TrimSpace(runID)).Scan(&key); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrRunflowNotFound
		}
		return "", err
	}
	return strings.TrimSpace(key), nil
}

// SetRunflowSessionKey 把这一轮 Run 绑到一条会话上。
//
// 节点侧已不再由 prepare 写它（plan §8.1 只保留 new_session / specified_session）；
// 调用方是 Router 选「接续」时的预置与历史 Run 的绑定。
//
// 先到先得：只在 session_key 还是空的时候写入，然后读回最终值。并行分支同时
// 首次执行时，两边都会尝试建会话，但只有一条会被记成 Run 的会话；调用方拿
// 返回的 key 去跑节点，落败的那条会话不会被使用。
//
// 刻意不走 saveRunflowTx / revision CAS：会话绑定不是运行状态，推进 revision
// 会让正在跑的 driver 撞 ErrRunConflict。
func (s *TaskStore) SetRunflowSessionKey(ctx context.Context, runID, sessionKey string) (string, error) {
	runID = strings.TrimSpace(runID)
	sessionKey = strings.TrimSpace(sessionKey)
	if runID == "" || sessionKey == "" {
		return "", errors.New("workflow run id and session key required")
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE runflows SET session_key=? WHERE id=? AND session_key=''`, sessionKey, runID); err != nil {
		return "", err
	}
	var current string
	if err := s.db.QueryRowContext(ctx, `SELECT session_key FROM runflows WHERE id=?`, runID).Scan(&current); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrRunflowNotFound
		}
		return "", err
	}
	return strings.TrimSpace(current), nil
}

// RunflowIDForSession 反查这条会话当前绑定的是哪一轮 Run。先看 Run 共享
// 会话（session_strategy=run 的默认形态），再看节点会话。查询带上 task_id：
// 同一会话 key 理论上不会跨任务，但脏数据不该把别任务的事件挂过来。
func (s *TaskStore) RunflowIDForSession(ctx context.Context, taskID, sessionKey string) (string, error) {
	taskID = strings.TrimSpace(taskID)
	sessionKey = strings.TrimSpace(sessionKey)
	if taskID == "" || sessionKey == "" {
		return "", nil
	}
	var runID string
	err := s.db.QueryRowContext(ctx, `
SELECT id FROM runflows
 WHERE task_id = ? AND session_key = ?
 ORDER BY created_at DESC, id DESC LIMIT 1`, taskID, sessionKey).Scan(&runID)
	if err == nil {
		return strings.TrimSpace(runID), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	err = s.db.QueryRowContext(ctx, `
SELECT r.id FROM runflow_nodes nr
  JOIN runflows r ON r.id = nr.run_id
 WHERE r.task_id = ? AND nr.session_key = ?
 ORDER BY nr.created_at DESC, nr.id DESC LIMIT 1`, taskID, sessionKey).Scan(&runID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(runID), nil
}

// LatestTaskSessionKey 返回「这条任务最近一次真正在用的会话」，供 Router 选择
// 接续（session_mode=continue）时把新一轮 Run 直接绑上去。
//
// 顺序：最近一条节点会话绑定 → 最近一轮 Run 的共享会话 → 任务主会话。节点绑定
// 排在前面是因为它反映「节点最后实际在哪条会话里跑」；Run 表次之是为了兜住
// 「节点行还没绑会话但 Run 已有共享会话」的情况。活动流已退役，不再从对话行回查。
func (s *TaskStore) LatestTaskSessionKey(ctx context.Context, taskID string) (string, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return "", errors.New("task id required")
	}
	var key string
	err := s.db.QueryRowContext(ctx,
		`SELECT n.session_key FROM runflow_nodes n JOIN runflows r ON r.id = n.run_id
		 WHERE r.task_id = ? AND n.session_key != '' ORDER BY n.updated_at DESC, n.rowid DESC LIMIT 1`,
		taskID).Scan(&key)
	if err == nil && strings.TrimSpace(key) != "" {
		return strings.TrimSpace(key), nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	err = s.db.QueryRowContext(ctx,
		`SELECT session_key FROM runflows WHERE task_id=? AND session_key != '' ORDER BY created_at DESC,rowid DESC LIMIT 1`,
		taskID).Scan(&key)
	if err == nil && strings.TrimSpace(key) != "" {
		return strings.TrimSpace(key), nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT main_session_key FROM tasks WHERE id=?`, taskID).Scan(&key); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(key), nil
}
