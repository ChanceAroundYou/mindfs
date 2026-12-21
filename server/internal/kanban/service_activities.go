package kanban

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Task 6 (Phase 2): per-root entry points for the conversation activity API.
//
// The plan's handler holds a single ActivityService/ActivityStore, but mindfs is
// multi-account and every task node lives in a per-root SQLite store. These
// helpers keep the HTTP layer free of store plumbing and give the (future)
// WebSocket wiring a single place to attach a broadcaster.

// ActivityServiceForRoot builds the ActivityService bound to one data-plane
// root. s.Workflows is the control-plane workflow store; the recommender
// degrades to the first available workflow when no LLM client is configured.
func (s *Service) ActivityServiceForRoot(rootID string) (*ActivityService, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	llm := s.workflowLLM
	s.mu.Unlock()
	svc := NewActivityService(store, s.Workflows, NewWorkflowRecommender(s.Workflows, llm))
	svc.SetWorkflowSources(s.LocalWorkflows, s.MirrorWorkflows)
	svc.SetWorkflowRemote(s.WorkflowRemote)
	s.mu.Lock()
	broadcaster := s.activityBroadcaster
	taskMessageBroadcaster := s.taskMessageBroadcaster
	s.mu.Unlock()
	svc.SetBroadcaster(broadcaster)
	svc.SetTaskMessageBroadcaster(taskMessageBroadcaster)
	svc.SetTurnTracker(&s.activityTurns)
	svc.SetCardNotifier(s.cardNotifier)
	// 提问卡的「出现 / 收口」要让看板立刻重拉任务卡（router ask 不写 aux 标志）。
	svc.SetTaskCardNotifier(s.NotifyTaskCardChanged)
	// 装配 Runflow 执行端口：通过 Service.WakeRunflow 触发实际执行
	svc.SetWorkflowExecutor(s)
	svc.SetWorktreeFinisher(s)
	svc.SetSessionMaintainer(s.sessionMaintainer)
	svc.SetSessionRepointer(s.sessionRepointer)
	// 装配合并分支解析器
	svc.SetBranchResolver(func(ctx context.Context, task Task, graph WorkflowDefinition) (string, error) {
		return s.snapshotRunIntegrationBranch(ctx, task, graph)
	})
	// D3 的执行入口守卫：同一时刻只有一个活动执行；停住的旧 Run 由下一条
	// workflow 留言整体取代。直连回合只做守卫，不冻结旧 Run。
	svc.SetRunLifecycle(s)
	svc.SetTaskMover(s)
	// 「用户答复 → 停住的节点」：重开一次带答复的尝试（Scope: G-MS）。
	svc.SetNodeAnswerer(s)
	svc.SetNodeRetrier(s)
	svc.SetNodeRestorer(s)
	svc.SetNodeInterrupter(s)
	svc.SetRunResumer(s.activityRunResumerPort())
	svc.SetRunCanceller(s)
	svc.SetNodeAdmin(s)
	svc.SetCommentAdmin(s)
	// complete_task 的应用端口：证据门 + 收尾都在 Service 上。
	svc.SetCompletionApplier(s)
	// Task Router P0：mode=off 返回 nil，ActivityService 连一次额外读取都不做。
	svc.SetRouter(s.RouterServiceForRoot(rootID))
	// 人工「终止」：打断主会话当前回合；终止标记挂在 Service 上，因为本函数每次
	// 调用都新建实例，而写标记（HTTP 侧）与读标记（跑回合的实例）不是同一个。
	svc.SetSessionTurnCanceller(s.sessionTurnCancellerFn())
	svc.SetNodeQuestionDeliverer(s)
	svc.SetWorkflowCommentSteerer(s.workflowCommentSteererFn())
	svc.SetTurnTerminations(s.turnTerminationsRegistry())
	// 巡检零变化去重（S5）：「这次说的和上次一样」要跨实例可见，同理挂 Service 上。
	svc.SetInspectionDedupe(s.inspectionDedupeRegistry())
	svc.SetApprovalCreator(s.ApprovalCreator())
	svc.SetApprovalUserProvider(s.ApprovalUser)
	config := s.RouterConfig()
	id := strings.TrimSpace(config.LocalNodeID)
	if id == "" {
		id = strings.TrimSpace(config.LocalNodeName)
	}
	svc.routerLocalNodeID = id
	return svc, nil
}

// WaitActivityTurnsIdle 等所有由本 Service 派发的异步对话回合退出。
// 只用于测试/停机收尾：先等回合（executeRunflow）把 driver 装好，再
// WaitRunflowIdle 才有确定的等待对象，不会在 TempDir 拆掉后继续写库。
func (s *Service) WaitActivityTurnsIdle(ctx context.Context) error {
	if s == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		s.activityTurns.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SetActivityBroadcaster 装配对话式活动流的广播端口（Task 7）。装配期调用一次；
// nil 表示不广播（单测/老装配行为不变）。
func (s *Service) SetActivityBroadcaster(b ActivityBroadcaster) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.activityBroadcaster = b
	s.mu.Unlock()
}

// SetTaskMessageBroadcaster 装配任务消息的广播端口。装配期调用一次；
// nil 表示不广播（单测/老装配行为不变）。
func (s *Service) SetTaskMessageBroadcaster(b TaskMessageBroadcaster) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.taskMessageBroadcaster = b
	s.mu.Unlock()
}

// SetWorkflowLLM 装配 workflow 自动选择的模型客户端。装配期调用一次；nil 时
// 推荐器按 id 顺序退回第一个可用 workflow（升级不配置时的兼容行为）。
func (s *Service) SetWorkflowLLM(client LLMClient) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.workflowLLM = client
	s.mu.Unlock()
}

// broadcastWorkflowActivity 把 driver/store 在同一进程里写入的活动同步给任务对话。
// 活动可能由后台 driver 产生，HTTP 创建路径的广播不会经过它；漏掉这一步时，
// HumanGate 卡要等整页重拉才出现或消失。
func (s *Service) broadcastWorkflowActivity(ctx context.Context, store *TaskStore, activity *TaskActivity, created bool, changes map[string]any) {
	if s == nil || store == nil || activity == nil {
		return
	}
	svc, err := s.ActivityServiceForRoot(store.root.ID)
	if err != nil {
		return
	}
	if created {
		svc.broadcastCreated(activity)
		return
	}
	svc.broadcastUpdated(activity, changes)
}

// CreateUserActivity is the HTTP-facing entry point: it resolves the root's
// task store, then delegates to ActivityService.CreateUserActivity.
func (s *Service) CreateUserActivity(
	ctx context.Context,
	rootID, taskID, body, workflowChoice string,
	workflowVersionID *string,
) (*TaskActivity, *TaskActivity, error) {
	activityService, err := s.ActivityServiceForRoot(rootID)
	if err != nil {
		return nil, nil, err
	}
	return activityService.CreateUserActivity(ctx, taskID, body, workflowChoice, workflowVersionID)
}

// CreateUserActivityWithAgent 带「本轮显式选择的 Agent」；HTTP 输入栏传值时走这里。
func (s *Service) CreateUserActivityWithAgent(
	ctx context.Context,
	rootID, taskID, body, workflowChoice string,
	workflowVersionID *string,
	agent string,
) (*TaskActivity, *TaskActivity, error) {
	return s.CreateUserActivityWithSelection(ctx, rootID, taskID, body, workflowChoice, workflowVersionID, TurnSelection{Agent: agent})
}

// CreateUserActivityWithSelection 同时带本轮显式选择的 Agent、模型与执行档位。
func (s *Service) CreateUserActivityWithSelection(
	ctx context.Context,
	rootID, taskID, body, workflowChoice string,
	workflowVersionID *string,
	selection TurnSelection,
) (*TaskActivity, *TaskActivity, error) {
	activityService, err := s.ActivityServiceForRoot(rootID)
	if err != nil {
		return nil, nil, err
	}
	return activityService.CreateUserActivityWithSelection(ctx, taskID, body, workflowChoice, workflowVersionID, selection)
}

// ListTaskActivities returns the conversation stream for one task. ActivityStore
// (not the legacy ListActivities projection) is used so status/summary survive.
func (s *Service) ListTaskActivities(ctx context.Context, rootID, taskID string) ([]*TaskActivity, error) {
	return s.ListTaskActivitiesWithHidden(ctx, rootID, taskID, false)
}

// ListTaskActivitiesWithHidden 在 includeHidden=true 时返回含隐藏行的完整流。
// 默认过滤由 ActivityStore 负责，这里只做任务归属校验。
func (s *Service) ListTaskActivitiesWithHidden(ctx context.Context, rootID, taskID string, includeHidden bool) ([]*TaskActivity, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return nil, err
	}
	if _, err := store.GetTask(ctx, taskID); err != nil {
		return nil, err
	}
	activities := NewActivityStore(store.db)
	if includeHidden {
		return activities.ListIncludingHidden(ctx, taskID)
	}
	return activities.List(ctx, taskID)
}

// GetTaskActivity loads one activity and verifies it belongs to taskID. The id
// alone is not a capability: crossing tasks within a root must still 404.
func (s *Service) GetTaskActivity(ctx context.Context, rootID, taskID, activityID string) (*TaskActivity, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return nil, err
	}
	if _, err := store.GetTask(ctx, taskID); err != nil {
		return nil, err
	}
	activity, err := NewActivityStore(store.db).Get(ctx, activityID)
	if err != nil {
		return nil, err
	}
	if activity.TaskID != strings.TrimSpace(taskID) {
		return nil, ErrActivityNotFound
	}
	return activity, nil
}

// SetTaskMainSessionKey 把纯对话模式建立的主会话记回任务。已有会话时幂等。
func (s *Service) SetTaskMainSessionKey(ctx context.Context, rootID, taskID, key string) error {
	store, err := s.taskStore(rootID)
	if err != nil {
		return err
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	key = strings.TrimSpace(key)
	if key == "" || task.MainSessionKey == key {
		return nil
	}
	task.MainSessionKey = key
	task.UpdatedAt = time.Now().UTC()
	return store.UpdateTask(ctx, task)
}

// ExecuteActivityWorkflow implements ActivityWorkflowExecutor by triggering
// the workflow runtime driver (WakeRunflow). 它只说「开始」，结算由
// projectWorkflowTaskStatus → settleWorkflowReply 在真实终态时完成。
func (s *Service) ExecuteActivityWorkflow(ctx context.Context, task Task, run *Runflow) error {
	return s.WakeRunflow(ctx, task.RootID, task.ID, "activity_created")
}

// updateWorkflowReplyProgress 把节点完成进度写到这一轮的 Agent 回复上
// （"步骤 i/n: 名称"）。进度是提示性的：任何失败都静默，不能影响运行。
func (s *Service) updateWorkflowReplyProgress(ctx context.Context, store *TaskStore, run *Runflow, nodeID string) {
	if s == nil || store == nil || run == nil {
		return
	}
	index, total, name, ok := workflowProgressNode(run, nodeID)
	if !ok {
		return
	}
	activity, err := NewActivityStore(store.db).ActivityByRunID(ctx, run.ID)
	if err != nil || activity == nil {
		return
	}
	if activity.Status != ActivityStatusRunning {
		return
	}
	body := fmt.Sprintf("步骤 %d/%d: %s", index, total, name)
	if err := NewActivityStore(store.db).UpdateBody(ctx, activity.ID, body); err != nil {
		return
	}
	activity.Body = body
	s.broadcastActivityUpdated(activity, map[string]any{"body": body})
}

// settleWorkflowReply 把一轮运行的真实终态写回 Router 的占位回复。
//
// 触发点：任务状态投影（节点终态、HumanGate 之后的继续）与取消。只有任务
// 进入终态或 waiting_user 时才落；运行中保持 running。
func (s *Service) settleWorkflowReply(ctx context.Context, store *TaskStore, run *Runflow) {
	if s == nil || store == nil || run == nil {
		return
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		return
	}
	activities := NewActivityStore(store.db)
	activity, err := activities.ActivityByRunID(ctx, run.ID)
	if err != nil || activity == nil {
		return
	}
	// 生命周期事件在结算窗口产生，且只依赖权威状态：投影可能只覆盖部分节点
	// （终态来自任务行），所以不能等到 workflowReplyOutcome 给出文案之后；
	// 判据与扫描共用 routerEventTerminalKind，写失败由下一次扫描补齐。
	s.emitRunTerminalRouterEvent(ctx, store, run)
	status, summary := workflowReplyOutcome(ctx, store, run)
	// 显式取消整任务时，即使部分节点早已 success 或投影停在 pending，这轮
	// 回复也属于操作员取消而不是成功结果。
	if task.Status == StatusCancelled {
		status, summary = ActivityStatusCancelled, workflowReplyReason(ctx, store, run)
	}
	if status == "" {
		return
	}
	// Router 已经用 purpose=summary 接管了这一行：它的正文就是转述，结算只推进
	// 状态，不再写兜底、也不再把节点原文带回来。
	if current, loadErr := activities.Get(ctx, activity.ID); loadErr == nil && current.Purpose == "summary" {
		if current.Status == status {
			return
		}
		if err := activities.UpdateStatus(ctx, current.ID, status, nil); err != nil {
			return
		}
		current.Status = status
		if updated, loadErr := activities.Get(ctx, current.ID); loadErr == nil {
			current = updated
		}
		s.broadcastActivityUpdated(current, activityStatusChanges(current, status, current.Summary))
		return
	}
	// 任务 #87 第 2 条：同一条 Run 重复结算（审批继续、启动对账）时，summary 可能
	// 已经被上一次结算压过。压缩只认「原文 → 压缩结果」这一份记录，识别到就
	// 沿用它，绝不把压缩结果盖回原文再压一次。
	raw := summary
	// worker 原文只交给异步压缩，绝不写进活动行/任务行：完成态先落结构化兜底，
	// 压缩成功后用 CAS 换成转述；失败则换成结构化报错。
	if status == ActivityStatusCompleted {
		if cached, ok := s.compressedReplyFor(activity.ID, raw); ok {
			summary = cached
		} else {
			summary = relayPendingSummary(ctx, activities, run.TaskID)
		}
	} else {
		summary = truncateSummary(strings.TrimSpace(summary))
	}
	activityChanged := !(status == activity.Status && (summary == "" || summary == activity.Summary))
	if activityChanged {
		if err := activities.UpdateStatus(ctx, activity.ID, status, &summary); err != nil {
			return
		}
		// 终态文案由 summary 提供；「步骤 i/n」是运行期提示，结算后就不成立了。
		_ = activities.ClearBody(ctx, activity.ID)
		activity.Status = status
		activity.Summary = summary
		activity.Body = ""
		if updated, loadErr := activities.Get(ctx, activity.ID); loadErr == nil {
			activity = updated
		}
		changes := activityStatusChanges(activity, status, summary)
		changes["body"] = ""
		s.broadcastActivityUpdated(activity, changes)
	}
	// 任务行上的结果摘要供看板/工作台卡片展示；不再有活动状态要改时也要补写，
	// 否则升级前已结算的回复会让卡片永远停在原始需求上。
	if task.ResultSummary != summary {
		_ = store.UpdateTaskResultSummary(ctx, run.TaskID, summary)
	}
	// 原文先落地（上面两处写入），再异步压缩：任何时刻用户都能看到结果，
	// 压缩只是把同一句话变短。pending 分支的调度自己会识别「已经压过」。
	if status == ActivityStatusCompleted {
		s.scheduleReplySummaryCompression(ctx, store, run, activity, raw)
	}
}

// backfillWorkflowReplySummaries 给升级前留下的空 summary 回复补一次可读结果。
// 只动 completed + run_id 非空 + summary 为空的行；settleWorkflowReply 内部按
// 当前任务状态重算，写入后该行不再命中查询，因此重复启动是幂等的。
func (s *Service) backfillWorkflowReplySummaries(ctx context.Context, store *TaskStore) {
	if s == nil || store == nil {
		return
	}
	activities, err := NewActivityStore(store.db).CompletedWorkflowRepliesWithoutSummary(ctx)
	if err != nil {
		return
	}
	for _, activity := range activities {
		if strings.TrimSpace(activity.RunID) == "" {
			continue
		}
		run, err := store.RunflowByID(ctx, activity.RunID)
		if err != nil || run == nil {
			continue
		}
		s.settleWorkflowReply(ctx, store, run)
	}
}

// resumeWorkflowReply 把停在 waiting_user 的占位回复重新标成 running。
// 触发点：HumanGate 批准、暂停后恢复 —— 同一个 Run 继续跑，不新开回复。
func (s *Service) resumeWorkflowReply(ctx context.Context, store *TaskStore, taskID string) {
	if s == nil || store == nil {
		return
	}
	run, found, err := s.runflowForTask(ctx, store, taskID)
	if err != nil || !found || run == nil {
		return
	}
	activities := NewActivityStore(store.db)
	activity, err := activities.ActivityByRunID(ctx, run.ID)
	if err != nil || activity == nil {
		return
	}
	if activity.Status != ActivityStatusWaitingUser && activity.Status != ActivityStatusPending {
		return
	}
	if err := activities.UpdateStatus(ctx, activity.ID, ActivityStatusRunning, nil); err != nil {
		return
	}
	activity.Status = ActivityStatusRunning
	s.broadcastActivityUpdated(activity, map[string]any{"status": ActivityStatusRunning})
}

// workflowReplyOutcome maps the **run's** projection to the reply the Router
// shows the user. 用 Run 而不是任务状态，是因为成功的一轮会把任务停在
// pending（待人处理）：如果看任务状态，成功的回复会被写成 pending，
// 用户永远看不到这一轮的结果。
//
// pending（停在等待上）表示这一轮没结束、在等人；它不是失败，回答后同一个
// Run 会继续。活动域的 waiting_user 是消息状态，不在任务状态收敛范围内。
//
// 这里只写「内容」，不写「壳」：状态徽标与占位文案由前端按 locale 渲染，
// 后端硬编码中文会让英文界面出现中英混排。
func workflowReplyOutcome(ctx context.Context, store *TaskStore, run *Runflow) (string, string) {
	switch ProjectStatusFromRun(run) {
	case StatusSuccess:
		return ActivityStatusCompleted, workflowReplySummary(ctx, store, run)
	case runflowStateFailed:
		return ActivityStatusFailed, workflowReplyReason(ctx, store, run)
	case StatusCancelled:
		return ActivityStatusCancelled, workflowReplyReason(ctx, store, run)
	case StatusPending:
		return ActivityStatusWaitingUser, workflowReplyReason(ctx, store, run)
	default:
		return "", ""
	}
}

// workflowReplySummary 取最后一个成功**Agent**节点输出里给人看的那段文字；
// 没有 Agent 产出就退回任意成功节点。条件/通知节点排在 Agent 后面很常见，
// 它们的输出是路由与簿记（{"route":"pass"}），不是用户要的结果。
// 绝不把 output 原样 JSON 出来当回复：那是节点之间的数据契约。
func workflowReplySummary(ctx context.Context, store *TaskStore, run *Runflow) string {
	runs, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return ""
	}
	kinds := workflowNodeKinds(run)
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].Status != RunflowNodeSuccess || kinds[runs[i].NodeID] != NodeKindAgent {
			continue
		}
		if summary := runflowNodeOutputSummary(runs[i]); summary != "" {
			return summary
		}
	}
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].Status != RunflowNodeSuccess {
			continue
		}
		if summary := runflowNodeOutputSummary(runs[i]); summary != "" {
			return summary
		}
	}
	return ""
}

// workflowNodeKinds 在 service_activities_node_kinds.go（500 行硬线拆分）。

// workflowReplyReason 取最近一条非成功节点留下的可读原因（纯原因，不加前缀
// 或冒号）。RunflowNode 本身不存 reason 列；能读的是节点输出里的 reason/prompt/summary。
func workflowReplyReason(ctx context.Context, store *TaskStore, run *Runflow) string {
	runs, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return ""
	}
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].Status == RunflowNodeSuccess || (runs[i].Status == RunflowNodePending && runs[i].PendingReason == "") {
			continue
		}
		if reason := runflowNodeText(runs[i], "reason", "error", "prompt", "summary"); reason != "" {
			return reason
		}
	}
	return ""
}
