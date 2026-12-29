package kanban

import (
	"context"
	"errors"
	"log"
	"strings"
)

// runTurn 异步执行一轮对话并登记生命周期。Add 必须在 go 之前同步完成：
// 否则等待方可能先看到计数为 0，随后回合才启动，收尾时又和它抢同一份临时库。
func (s *ActivityService) runTurn(ctx context.Context, fn func(context.Context)) {
	ctx = context.WithoutCancel(ctx)
	if s.turnWG != nil {
		s.turnWG.Add(1)
	}
	go func() {
		if s.turnWG != nil {
			defer s.turnWG.Done()
		}
		fn(ctx)
	}()
}

// newAgentActivity 造一条 agent 回复占位行（未落库）。choice 决定旧路径把它
// 当作「纯对话」还是某个 workflow 的回复。
func (s *ActivityService) newAgentActivity(task Task, choice string) *TaskActivity {
	return &TaskActivity{
		ID:             newID("act"),
		TaskID:         task.ID,
		RootID:         task.RootID,
		Type:           ActivityTypeAgentReply,
		Role:           RoleAgent,
		Body:           "",
		Status:         ActivityStatusPending,
		WorkflowChoice: choice,
	}
}

// ensureAgentActivity 复用调用方已同步落库的占位回复；没有时才新插一条。
// Route 模式必须先有占位（用户点发送立刻能看到「正在想」），回落路径必须复用
// 同一条，否则一次留言会出现两条 agent 回复。
func (s *ActivityService) ensureAgentActivity(ctx context.Context, task Task, choice string, placeholder *TaskActivity) (*TaskActivity, error) {
	if placeholder != nil {
		return placeholder, nil
	}
	agentAct := s.newAgentActivity(task, choice)
	if err := s.activities.Insert(ctx, agentAct); err != nil {
		return nil, err
	}
	s.broadcastCreated(agentAct)
	return agentAct, nil
}

// prepareRouterTurn 允许协调正在执行的节点，任务暂停、结束和其他错误仍立即反馈。
func (s *ActivityService) prepareRouterTurn(ctx context.Context, task Task, placeholder *TaskActivity) error {
	if s.lifecycle == nil {
		return nil
	}
	err := s.lifecycle.PrepareNewUserTurn(ctx, task, false)
	if err == nil || errors.Is(err, ErrWorkflowTurnActive) {
		return nil
	}
	s.failActivity(ctx, placeholder, err)
	return err
}

// prepareUserTurn 把「新一轮开始」的守卫/取代交给状态机端口。失败只写回这一轮
// 的占位回复：用户留言已经落库，不能因为拒绝而消失。
func (s *ActivityService) prepareUserTurn(ctx context.Context, task Task, supersede bool, agentAct *TaskActivity) error {
	if s == nil || s.lifecycle == nil {
		return nil
	}
	if err := s.lifecycle.PrepareNewUserTurn(ctx, task, supersede); err != nil {
		s.failActivity(ctx, agentAct, err)
		return err
	}
	return nil
}

// beginRunflow 落一个 Runflow 并把它挂到占位回复上。
//
// Run 创建失败不向上抛：用户留言已经落库，把失败写回 Agent 回复（status=failed
// + error summary）比让整条留言消失更符合对话模型。真正的输入错误（空留言、
// 非法 choice）在调用方已经提前拒绝。
func (s *ActivityService) beginRunflow(
	ctx context.Context,
	task Task,
	userInput string,
	choice string,
	versionID *string,
	userActivityID string,
	placeholder *TaskActivity,
	selection TurnSelection,
) (*TaskActivity, error) {
	agentAct, err := s.ensureAgentActivity(ctx, task, choice, placeholder)
	if err != nil {
		return nil, err
	}
	// 没有工作流库的节点（worker）也能跑内置单节点 Workflow：定义是代码拥有的，
	// 不依赖目录。只有 empty（自动选择）允许回落到内置 workflow；显式指定版本的
	// 留言必须可见地失败：库为空不是吞掉「版本不存在」的理由（控制面缓存/本地
	// 草稿/镜像任一非空都算有库）。
	if choice == CommentWorkflowChoiceEmpty && !s.ensureWorkflowCatalog(ctx) {
		log.Printf("[workflow] no workflow library on this node, falling back to built-in workflow task=%s choice=%s", task.ID, choice)
		// 复用上面已经建好的回复行：再传原 placeholder（可能为 nil）会多插一条回复。
		return s.beginBuiltInRun(ctx, task, userInput, userActivityID, agentAct, CommentWorkflowChoiceDisabled, selection)
	}
	// workflow 回合除了守 D3，还要把停在 waiting_user 的旧 Run 冻结掉：
	// 否则新建 Run 会被绑定守卫拒绝，或者建成一条 driver 永不推进的僵尸 Run。
	if guardErr := s.prepareUserTurn(ctx, task, true, agentAct); guardErr != nil {
		return agentAct, nil
	}
	version, err := s.resolveWorkflowVersion(ctx, userInput, choice, versionID)
	if (errors.Is(err, ErrNoRecommendation) || errors.Is(err, ErrNoAvailableWorkflows)) && choice == CommentWorkflowChoiceEmpty {
		// No usable recommendation and the user did not name a workflow: start a
		// built-in single-node workflow run instead of silently picking an
		// arbitrary workflow (direct fallback is gone after the migration).
		log.Printf("[workflow] no recommendation, falling back to built-in workflow task=%s", task.ID)
		return s.beginBuiltInRun(ctx, task, userInput, userActivityID, agentAct, CommentWorkflowChoiceDisabled, selection)
	}
	if err == nil {
		_, err = s.persistRunflow(ctx, task, version, userActivityID, agentAct, "", "")
	}
	if err != nil {
		s.failActivity(ctx, agentAct, err)
	}
	return agentAct, nil
}

// beginRunflowVersion 是 route 的 run_workflow：版本已由决策指定（或已
// 解析成最新版），不再经过 recommender 重新挑 workflow。
func (s *ActivityService) beginRunflowVersion(
	ctx context.Context,
	task Task,
	version WorkflowVersion,
	userActivityID string,
	placeholder *TaskActivity,
	sessionMode string,
) (*TaskActivity, error) {
	agentAct, err := s.ensureAgentActivity(ctx, task, CommentWorkflowChoiceEmpty, placeholder)
	if err != nil {
		return nil, err
	}
	if guardErr := s.prepareUserTurn(ctx, task, true, agentAct); guardErr != nil {
		return agentAct, nil
	}
	if _, err := s.persistRunflow(ctx, task, version, userActivityID, agentAct, sessionMode, ""); err != nil {
		s.failActivity(ctx, agentAct, err)
	}
	return agentAct, nil
}

// persistRunflow creates the data-plane run, links it to the agent activity,
// and (when an executor is wired) starts asynchronous execution.
//
// sessionMode 只影响 Run 的共享会话（session_strategy=run）：continue 时
// 先绑定任务最近实际在用的会话，new/空则留空，由第一个节点惰性建新会话。
//
// runID 为空时随机生成（旧调用方）；结构化启动传入确定性 ID（routeLaunchRunID）。
// agentAct 为 nil 时不写活动行链接与广播（G-WTQ 退役：新运行时没有占位行）。
func (s *ActivityService) persistRunflow(ctx context.Context, task Task, version WorkflowVersion, userActivityID string, agentAct *TaskActivity, sessionMode string, runID string) (*Runflow, error) {
	if s.tasks == nil {
		return nil, errors.New("task store unavailable")
	}
	run := &Runflow{
		ID:             pickRunID(runID),
		TaskID:         task.ID,
		WorkflowID:     version.WorkflowID,
		Version:        version.Version,
		Revision:       1,
		Graph:          cloneGraph(version.Graph),
		TriggeredBy:    WorkflowTriggeredByUser,
		ActivityID:     userActivityID,
		NodeStates:     map[string]string{},
		NodeOutputs:    map[string]map[string]any{},
		SelectedRoutes: map[string]string{},
		LoopState:      map[string]*LoopState{},
		LoopExitExpr:   map[string]string{},
	}
	if strings.TrimSpace(sessionMode) == RouterSessionModeContinue {
		// 接续：绑到任务最近实际在用的会话。查不到就留空，退化成新会话 ——
		// 「接续不了」不该让这一轮直接失败。
		if key, err := s.tasks.LatestTaskSessionKey(ctx, task.ID); err == nil {
			run.SessionKey = key
		}
	}
	if s.branch != nil {
		branch, err := s.branch(ctx, task, version.Graph)
		if err != nil {
			return nil, err
		}
		run.IntegrationBranch = branch
	}
	// worktree_path / input 在调用点解析：当前任务没有 worktree 时回落到项目根，
	// 绝不沿用保存时来源任务的默认 worktree。触发留言 body 为空时 input 回落到
	// 任务最近一条用户输入（与迁移路径一致）；仍为空则交给下面的校验报错。
	worktreePath := strings.TrimSpace(task.WorktreePath)
	if worktreePath == "" {
		worktreePath = s.tasks.root.RootPath
	}
	input := ""
	if s.activities != nil && strings.TrimSpace(userActivityID) != "" {
		if act, err := s.activities.Get(ctx, userActivityID); err == nil && act != nil {
			input = act.Body
		}
	}
	if fact, ok := ctx.Value(ordinaryLaunchKey{}).(*ordinaryLaunch); ok {
		input = fact.message.Body
	}
	if strings.TrimSpace(input) == "" {
		input = WorkflowPromptValues(ctx, s.tasks, &Runflow{TaskID: task.ID}, task)["previous_input"]
	}
	overrides := map[string]string{
		"project_path":  s.tasks.root.RootPath,
		"worktree_path": worktreePath,
		"branch":        run.IntegrationBranch,
		"input":         input,
	}
	// Run 创建点是 fail-closed 边界：发布后的图必须在落库前全部绑定完成。即使
	// 版本没有声明参数也要校验 —— 图里出现参数表里没有的占位符同样拒绝。
	if err := validateWorkflowParameterValues(version.Graph, workflowParameterEffectiveValues(version.Parameters, overrides), "workflow run"); err != nil {
		return nil, err
	}
	run.Graph = BindWorkflowParameters(version.Graph, version.Parameters, overrides)
	if err := s.tasks.CreateRunflowAndSetEngine(ctx, run); err != nil {
		return nil, err
	}
	activityID := ""
	if agentAct != nil {
		if err := s.activities.SetWorkflowLink(ctx, agentAct.ID, run.ID, version.Version); err != nil {
			return nil, err
		}
		agentAct.RunID = run.ID
		agentAct.WorkflowVersionID = version.Version
		s.broadcastUpdated(agentAct, map[string]any{
			"runflow_id":          run.ID,
			"workflow_version_id": version.Version,
		})
		activityID = agentAct.ID
	}
	if s.executor != nil && !ordinaryPermitStart(ctx) {
		// The HTTP request returns before the run finishes; the turn is detached
		// from the response writer but still tracked for test/shutdown waits.
		s.runTurn(ctx, func(ctx context.Context) {
			s.executeRunflow(ctx, task, run, activityID)
		})
	}
	return run, nil
}

// executeRunflow 只负责把占位回复推进到 running 并唤醒运行层。
// 终态不在这里写：唤醒是异步的，运行层会在真正结算时回写
// （Service.settleWorkflowReply），审批后继续跑也走同一条回写路径。
//
// activityID 为空（结构化启动，G-WTQ 退役后无占位行）时跳过活动行状态门与
// 广播；Run 的取消/结算判定由执行器自身负责。
func (s *ActivityService) executeRunflow(ctx context.Context, task Task, run *Runflow, activityID string) {
	if s == nil || s.executor == nil {
		return
	}
	if strings.TrimSpace(activityID) != "" {
		// 结算可能先于启动 goroutine 落库；running 不能覆盖终态，否则重连后
		// 这条回复会一直停在「执行中」。
		started, err := s.activities.MarkRunningIfActive(ctx, activityID)
		if err != nil {
			// 状态读写在 SQLite 锁竞争下可能短暂失败；启动本身不能被它挡住。
			_ = s.activities.UpdateStatus(ctx, activityID, ActivityStatusRunning, nil)
			started = true
		}
		if !started {
			return
		}
	}
	// 回合已经进入执行（Router 决策、等待首个节点都算），任务头不能还写待开始。
	s.markTurnTaskRunning(ctx, task.ID)
	if strings.TrimSpace(activityID) != "" {
		s.broadcastUpdatedByID(ctx, activityID, map[string]any{"status": ActivityStatusRunning})
	}

	if err := s.executor.ExecuteActivityWorkflow(ctx, task, run); err != nil {
		_ = s.OnRunflowFailed(ctx, run.ID, err.Error())
	}
}
