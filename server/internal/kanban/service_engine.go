package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// 这里记录任务的路由绑定，不提供第二套执行引擎。
const (
	EngineConversation = "conversation" // 由 Router 按留言创建 Runflow
	EngineWorkflow     = "workflow"     // 显式绑定 Runflow
)

var ErrTaskAlreadyWorkflow = errors.New("task already migrated to workflow run")

// TaskEngine 是一个任务的执行引擎绑定。
type TaskEngine struct {
	TaskID    string    `json:"task_id"`
	Engine    string    `json:"engine"`
	RunflowID string    `json:"runflow_id,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// migrateTaskEngines 建执行引擎绑定表。幂等；挂在 migrate() 的显式接线里，
// 不在运行时路径上懒建表。
func (s *TaskStore) migrateTaskEngines() error {
	_, err := s.db.Exec(schemaTaskEnginesDDL)
	return err
}

// taskEngineOf 读任务绑定的引擎；没有行即对话（存量零改动）。
func taskEngineOf(ctx context.Context, db queryRower, taskID string) (TaskEngine, error) {
	var e TaskEngine
	var ts string
	err := db.QueryRowContext(ctx,
		`SELECT task_id, engine, runflow_id, updated_at FROM task_execution_engines WHERE task_id=?`, taskID).
		Scan(&e.TaskID, &e.Engine, &e.RunflowID, &ts)
	if errors.Is(err, sql.ErrNoRows) {
		return TaskEngine{TaskID: taskID, Engine: EngineConversation}, nil
	}
	if err != nil {
		return TaskEngine{}, err
	}
	if e.Engine == "legacy" {
		e.Engine = EngineConversation
	}
	e.UpdatedAt = parseDBTime(ts)
	return e, nil
}

// TaskEngineForStore exposes the engine binding for a caller that already routed to the task node.
func (s *TaskStore) TaskEngine(ctx context.Context, taskID string) (TaskEngine, error) {
	return taskEngineOf(ctx, s.db, taskID)
}

// setTaskEngine 写绑定（幂等：同 task 覆盖）。只能由迁移在「Runflow 已落库之后」调用，
// 否则会出现引擎切过去却没有 Run 可跑的空窗。
func setTaskEngine(ctx context.Context, db *sql.DB, taskID, engine, runID string) error {
	_, err := db.ExecContext(ctx,
		`INSERT INTO task_execution_engines(task_id, engine, runflow_id, updated_at) VALUES(?,?,?,?)
		 ON CONFLICT(task_id) DO UPDATE SET engine=excluded.engine, runflow_id=excluded.runflow_id, updated_at=excluded.updated_at`,
		taskID, engine, runID, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// MigrateTaskToRunflow 把一个存量任务显式迁移到 Runflow 引擎。
//
// 语义（spec「新旧执行模型互斥」）：
//   - 只有显式调用才迁移，绝不批量转换存量任务；
//   - 迁移生成一份独立、内联的图快照，来源是**显式指定的已发布版本**；任务身上没有
//     阶段（2026-11 已彻底删除），所以 version 必填，不存在「按 Stages 逐段映射」的
//     兼容分支。之后该任务不再由对话/直连引擎推进，也不双写两份运行模型；
//   - 图快照先落库、引擎标记后落库：中途失败只是多一份没人引用的 Run，任务仍是
//     原引擎，不会出现「引擎切了但没有可跑的 Run」；
//   - 已迁移的任务再次调用返回 ErrTaskAlreadyWorkflow（幂等拒绝，不改任何状态）；
//   - 终态任务拒绝迁移（没有可推进的活，迁移只会制造无人认领的 Run）。
func (s *Service) MigrateTaskToRunflow(ctx context.Context, rootID, taskID, versionID, author string) (*Runflow, TaskEngine, error) {
	if s == nil {
		return nil, TaskEngine{}, errors.New("kanban service not configured")
	}
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return nil, TaskEngine{}, err
	}
	if isTerminalStatus(task.Status) {
		return nil, TaskEngine{}, fmt.Errorf("task is terminal (%s): 终态任务无需迁移", task.Status)
	}
	cur, err := taskEngineOf(ctx, store.db, task.ID)
	if err != nil {
		return nil, TaskEngine{}, err
	}
	if cur.Engine == EngineWorkflow {
		return nil, cur, ErrTaskAlreadyWorkflow
	}

	graph, resolvedVersion, params, err := s.migrationGraph(ctx, versionID)
	if err != nil {
		return nil, TaskEngine{}, err
	}
	// 版本图可能是在别的 root（或空 root）下编辑的；Run 跑在这张任务的库里，
	// 图必须跟着任务走，否则节点解析出的工作区与 Run 存放位置不一致。
	graph.RootID = task.RootID
	integrationBranch, err := s.snapshotRunIntegrationBranch(ctx, task, graph)
	if err != nil {
		// D11：没有可用 target 就不建 Run；运行期不允许隐式回落 "main"。
		return nil, TaskEngine{}, err
	}
	// 与普通 Run 创建点一致：worktree_path 缺失时回落到项目根，input 用任务
	// 最近一条用户输入，随后在落库前做 fail-closed 参数校验。
	worktreePath := strings.TrimSpace(task.WorktreePath)
	if worktreePath == "" {
		worktreePath = store.root.RootPath
	}
	promptValues := WorkflowPromptValues(ctx, store, &Runflow{TaskID: task.ID}, task)
	overrides := map[string]string{
		"project_path":  store.root.RootPath,
		"worktree_path": worktreePath,
		"branch":        integrationBranch,
		"input":         promptValues["previous_input"],
	}
	if err := validateWorkflowParameterValues(graph, workflowParameterEffectiveValues(params, overrides), "workflow run migration"); err != nil {
		return nil, TaskEngine{}, err
	}
	graph = BindWorkflowParameters(graph, params, overrides)
	run := &Runflow{ID: newRunID(), TaskID: task.ID, Version: resolvedVersion, Revision: 1, Graph: cloneGraph(graph),
		IntegrationBranch: integrationBranch,
		NodeStates:        map[string]string{}, NodeOutputs: map[string]map[string]any{}, SelectedRoutes: map[string]string{},
		LoopState: map[string]*LoopState{}, LoopExitExpr: map[string]string{}}
	// Store snapshot and task-engine binding atomically in this task node's SQLite database.
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		return nil, TaskEngine{}, err
	}

	engine, err := taskEngineOf(ctx, store.db, taskID)
	if err != nil {
		return nil, TaskEngine{}, err
	}
	_ = store.AddEvent(ctx, TaskEvent{
		ID:        newID("evt"),
		TaskID:    task.ID,
		Type:      "task_migrated_to_workflow",
		Payload:   fmt.Sprintf(`{"runflow_id":%q,"version":%q,"author":%q}`, run.ID, versionID, strings.TrimSpace(author)),
		CreatedAt: time.Now().UTC(),
	})
	// Migration is an approved trigger (D1): persist first, then wake the
	// per-task driver. A wake failure leaves the run persisted and actionable by
	// the next RunNow/resume instead of rolling back the migration.
	_ = s.WakeRunflow(ctx, rootID, task.ID, "migration")
	return run, engine, nil
}

// migrationGraph 取迁移用的不可变版本图。
//
// 任务身上没有阶段了（2026-11 决策），所以这里唯一合法的来源是显式 version：
// 以前「不带 version 就按 Stages 逐段映射」的兼容分支随阶段概念一起删除。
func (s *Service) migrationGraph(ctx context.Context, versionID string) (WorkflowDefinition, string, []WorkflowParameter, error) {
	versionID = strings.TrimSpace(versionID)
	if versionID == "" {
		return WorkflowDefinition{}, "", nil, errors.New("version required: 任务已无阶段，迁移必须指定 workflow version")
	}
	if s.Workflows == nil {
		return WorkflowDefinition{}, "", nil, errors.New("workflow control-plane store unavailable")
	}
	ver, err := s.Workflows.GetVersion(ctx, versionID)
	if err != nil {
		return WorkflowDefinition{}, "", nil, fmt.Errorf("workflow version %q: %w", versionID, err)
	}
	return ver.Graph, ver.Version, ver.Parameters, nil
}

// taskRunsOnWorkflow 报任务是否已经切到 Runflow 引擎。
func (s *Service) taskRunsOnWorkflow(ctx context.Context, store *TaskStore, taskID string) bool {
	e, err := taskEngineOf(ctx, store.db, taskID)
	if err != nil {
		return false
	}
	return e.Engine == EngineWorkflow
}

// TaskEngineFor 读任务当前的执行引擎绑定（供 UI 判断是否展示运行视图）。
func (s *Service) TaskEngineFor(ctx context.Context, rootID, taskID string) (TaskEngine, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return TaskEngine{}, err
	}
	if _, _, err := s.loadForMove(ctx, rootID, taskID); err != nil {
		return TaskEngine{}, err
	}
	return taskEngineOf(ctx, store.db, taskID)
}

// TaskStoreForRoot returns the task-node store after normal root routing. Callers must supply
// rootID from the task's explicit data-plane scope; this is not a control-plane store.
func (s *Service) TaskStoreForRoot(rootID string) (*TaskStore, error) {
	return s.taskStore(rootID)
}
