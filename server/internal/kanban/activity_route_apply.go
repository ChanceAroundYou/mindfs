package kanban

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

// routeApplyState 在一条决策的动作序列内复用同一份占位回复：第一条回复类动作
// 占用它，后续动作用新活动或隐藏它。
type routeApplyState struct {
	placeholder *TaskActivity
	used        bool
	// settleSummarySeq 是结算回合里承担总结的那条 say（-1 = 不适用）。
	settleSummarySeq int
}

func (st *routeApplyState) take() *TaskActivity {
	if st == nil || st.used || st.placeholder == nil {
		return nil
	}
	st.used = true
	return st.placeholder
}

// ApplyRouteActions 按 seq 顺序应用 Router 决策。用户留言的每条动作先
// ClaimAppliedSeq，抢占成功才执行 —— 进程重启或重复投递时，已经应用过的动作
// 必须跳过，不能重复建 Run / 插活动。
//
// 运行期事件相反：启动占位行用确定 effect ID（routeLaunchEffectActivityID），
// 重复应用只会改写同一行。所以它先写效果、后推游标。倒过来一旦崩在两者之间，
// 重放就会把这条当成已应用，用户永远看不到这次启动。
func (s *ActivityService) ApplyRouteActions(ctx context.Context, decision *RouterDecision) (applyErr error) {
	if s == nil || s.tasks == nil || s.activities == nil {
		return errors.New("activity service not configured")
	}
	if decision == nil {
		return errors.New("router decision required")
	}
	task, err := s.tasks.GetTask(ctx, decision.TaskID)
	if err != nil {
		return fmt.Errorf("load task for summary decision: %w", err)
	}
	state := &routeApplyState{settleSummarySeq: -1}
	if id := strings.TrimSpace(decision.PlaceholderActivityID); id != "" {
		if act, loadErr := s.activities.Get(ctx, id); loadErr == nil {
			state.placeholder = act
		}
	}
	defer func() {
		if applyErr != nil && !state.used {
			if err := s.failUnusedRoutePlaceholder(ctx, decision, applyErr.Error()); err != nil {
				applyErr = errors.Join(applyErr, fmt.Errorf("finish router placeholder: %w", err))
			}
		}
	}()
	if s.settledRunSucceeded(ctx, decision) {
		state.settleSummarySeq = settleSummaryActionSeq(decision, task)
	}
	// 会话回合结算同样是收尾回合（与 summaryTriggerAllowed 同口径），但它没有 Run
	// 可判定「真的跑成了」，所以判据换成「这一轮有没有真实
	// 执行结果」：会话里跑过工具（decision.HadToolCalls）才把最后一条 say 提升成
	// 总结；纯文本闲聊不提升 —— 每轮会话都结算，全升会把普通进度顶成卡片结论。
	// 线上 #68 正是「Router 说对了、说了四条待决策项，但写成 progress，永远不落
	// 任务摘要」，卡片上只剩压缩器那段短句。
	if decision.TriggerKind == RouterTriggerTurnSettled {
		state.settleSummarySeq = settleSummaryActionSeq(decision, task)
	}
	userAct, err := s.routeMessageAnchor(ctx, decision, task)
	if err != nil {
		return err
	}
	store := NewRouterStore(s.tasks.db)
	runtimeEvent := decision.TriggerKind != RouterTriggerUserMessage
	for _, action := range decision.Actions {
		if !runtimeEvent {
			claimed, err := store.ClaimAppliedSeq(ctx, decision.ID, action.Seq)
			if err != nil {
				return fmt.Errorf("claim seq %d: %w", action.Seq, err)
			}
			if !claimed {
				continue
			}
		}
		skipApply, tracked, err := s.reconcileRouteReplyBeforeApply(ctx, decision, action)
		if err != nil {
			return fmt.Errorf("reconcile reply for %s(seq=%d): %w", action.Kind, action.Seq, err)
		}
		if !skipApply {
			if err := s.applyCheckedRouteAction(ctx, decision, userAct, state, action); err != nil {
				return err
			}
			if tracked {
				if err := s.finishRouteReplyApplied(ctx, decision, action); err != nil {
					return fmt.Errorf("mark reply applied for %s(seq=%d): %w", action.Kind, action.Seq, err)
				}
			}
		}
		if runtimeEvent {
			if err := store.AdvanceAppliedSeq(ctx, decision.ID, action.Seq); err != nil {
				return fmt.Errorf("advance seq %d: %w", action.Seq, err)
			}
		}
	}
	return nil
}

// applyCheckedRouteAction 取任务、做用户留言的状态闸门，再执行动作。运行期
// 事件只在 Run 结算后汇报，任务本来就是终态，所以闸门只属于用户留言。
func (s *ActivityService) applyCheckedRouteAction(
	ctx context.Context,
	decision *RouterDecision,
	userAct *TaskActivity,
	state *routeApplyState,
	action RouterAction,
) error {
	// The model and previous actions may have yielded to an operator decision.
	task, err := s.tasks.GetTask(ctx, decision.TaskID)
	if err != nil {
		return err
	}
	// 运行期事件回合是「汇报」，不是对任务的再操作：Run 结算后任务本来就该
	// 是终态，同一个终态闸门会把汇报本身挡成失败。用户留言保持原语义。
	if decision.TriggerKind == RouterTriggerUserMessage {
		if err := routeTaskStatusError(task.Status); err != nil {
			return err
		}
	}
	if err := s.applyRouteAction(ctx, decision, task, userAct, state, action); err != nil {
		return fmt.Errorf("apply %s(seq=%d): %w", action.Kind, action.Seq, err)
	}
	return nil
}

// Only close the original, still-empty reply. A retried decision may load a reply
// already claimed by a worker or filled by an earlier action.
//
// 兼容（旧运行时）：新运行时没有占位行（PlaceholderActivityID 为空），本函数
// 直接返回 nil；只有旧触发路径的占位行需要失败写回。
func (s *ActivityService) failUnusedRoutePlaceholder(ctx context.Context, decision *RouterDecision, reason string) error {
	id := strings.TrimSpace(decision.PlaceholderActivityID)
	if id == "" {
		return nil
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := s.activities.db.ExecContext(ctx, `
UPDATE task_activities SET status=?, summary=?, updated_at=?, completed_at=?
WHERE id=? AND task_id=? AND type=? AND role=? AND status=?
  AND hidden=0 AND run_id='' AND router_decision_id='' AND body='' AND summary=''`,
		ActivityStatusFailed, reason, nowStr, nowStr,
		id, decision.TaskID, ActivityTypeAgentReply, RoleAgent, ActivityStatusPending)
	if err != nil {
		return err
	}
	updated, err := result.RowsAffected()
	if err == nil && updated > 0 {
		if act, loadErr := s.activities.Get(ctx, id); loadErr == nil {
			s.broadcastUpdated(act, activityStatusChanges(act, ActivityStatusFailed, reason))
		}
	}
	return err
}

func (s *ActivityService) applyRouteAction(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	userAct *TaskActivity,
	state *routeApplyState,
	action RouterAction,
) error {
	// Task 10：Router 是唯一生成/修改计划、选择 Connector、汇总报告和推进 Run 的
	// Leader。动作在产生副作用之前先过角色闸门；越权动作 fail closed，错误会带
	// role/capability/actor 诊断并随 decision 落库，成为可诊断轨迹。
	origin := RouteDecisionOrigin(decision, userAct)
	if err := AuthorizeRouterAction(origin.Role, action, origin.Actor); err != nil {
		return err
	}
	// 没有来源留言的巡检回合只能回话，或写一条不依赖留言锚点的监管说明/升级卡。
	// 收尾、起 Run、投递等动作都需要留言当锚点（回复绑定、证据、投递目标），
	// 没有它就不是「巡检发现问题」，而是「凭空操作任务」。notify_user / escalate
	// 的 applier 本来就不接收 userAct；监管动作的事实校验在 validateSupervisionActions
	// （按任务/Run 事实，不按回合来源）。这里放行它们，真正修掉巡检发现问题却只留下拒绝说明的现场。
	// silent 也放行（S5）：巡检零变化时本来就该什么都不说 —— 它没有副作用，
	// 拒掉只会把「没变化」逼成一条被拒说明，比沉默更吵。
	// 只对巡检类触发判定：直接调用的应用测试与用户留言回合没有留言是另一回事，
	// 不在这里改变它们的语义。
	// 先拒无留言动作再开审批：未知/退役动作必须按来源守卫立即拒绝，不能先
	// 伪装成可审批动作。
	if userAct == nil && routerTurnAllowsNoUserActivity(string(decision.TriggerKind)) &&
		!routeActionAllowedWithoutUserActivity(string(decision.TriggerKind), action.Kind) {
		// 拒掉之后必须留一条可见说明。否则整轮 failed 只在日志里，用户侧
		// 零变化 —— 现场就是这样：巡检发现了问题、动作被拒、谁也不知道
		// （rdec_47d5992f117dc51b）。
		if noteErr := s.recordRejectedInspectionAction(ctx, decision, task, action); noteErr != nil {
			log.Printf("[router] reject.notice.error id=%s seq=%d err=%v", decision.ID, action.Seq, noteErr)
		}
		return fmt.Errorf("action %q requires an originating user activity", action.Kind)
	}
	if RouterActionNeedsApproval(action) {
		if err := s.requestRouterActionApproval(ctx, decision, task, action); err != nil {
			return err
		}
		return nil
	}
	return s.applyRouteActionKind(ctx, decision, task, userAct, state, action)
}

// applyRouteRenameTask 把 Router 概括的首条留言写成任务名。
//
// 命名是元数据，不是执行：已有名字（用户起过，或前面某轮已经命名）直接跳过；
// 任何失败只记日志、返回 nil —— 一个名字失败不能让同轮的执行动作一起失败。
func (s *ActivityService) applyRouteRenameTask(ctx context.Context, task Task, action RouterAction) error {
	name := normalizeRouterTaskName(action.TaskName)
	if name == "" || routerTaskNameUnits(name) > routerTaskNameMaxUnits {
		log.Printf("[kanban] rename_task skipped for %s: invalid name %q", task.ID, action.TaskName)
		return nil
	}
	if s.tasks == nil {
		return nil
	}
	current, err := s.tasks.GetTask(ctx, task.ID)
	if err != nil {
		log.Printf("[kanban] rename_task: load task %s: %v", task.ID, err)
		return nil
	}
	if strings.TrimSpace(current.Name) != "" {
		return nil
	}
	name = TrimTaskSessionNameSuffix(name, current.TaskNumber)
	if strings.TrimSpace(name) == "" {
		return nil
	}
	current.Name = name
	current.UpdatedAt = time.Now().UTC()
	if err := s.tasks.UpdateTask(ctx, current); err != nil {
		log.Printf("[kanban] rename_task: update task %s: %v", task.ID, err)
		return nil
	}
	// 看板卡片从任务详情取名字；不通知的话要等下一次整包刷新才看到。
	s.notifyTaskCard(ctx, task.ID)
	return nil
}

// applyRouteComplete 把 Router 的收尾意图交给服务层求值：证据成立才收尾，
// 不成立只写缺口、任务原地不动。收尾要停 driver、冻结 Run，所以走端口而不是
// 在这里直接改库。
func (s *ActivityService) applyRouteComplete(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	if s.completion == nil {
		return errors.New("complete_task is not available: completion applier not configured")
	}
	if s.tasks == nil {
		return errors.New("complete_task: task store missing")
	}
	return s.completion.CompleteTaskFromRouter(ctx, s.tasks, task, *decision, action)
}

// applyRouteAskUser 把提问只落成 PendingAsk：问题正文已在 Router 会话转录里，
// 提问卡只是「等你回答」的投影，不再写提问活动行。回答经统一作答入口落成
// 下一条用户留言（message_queue）；旧提问活动卡已退役。
func (s *ActivityService) applyRouteAskUser(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	userAct *TaskActivity,
	state *routeApplyState,
	action RouterAction,
) error {
	if len(action.Answers) > 0 {
		return errors.New("ask_user cannot answer a question; only the user answers Router questions")
	}
	question := strings.TrimSpace(action.Question)
	if question == "" {
		question = strings.TrimSpace(action.Body)
	}
	if question == "" {
		return errors.New("ask_user question required")
	}
	// 迁移期 comment: 回合可能还留着占位回复行：提问不再落活动行，
	// 把占位收口为隐藏，避免旧对话流里留一条悬空的「待回复」。
	if err := s.hideRouteActivity(ctx, state, nil, "提问已落待办"); err != nil {
		return err
	}
	ask, err := s.createRouterQuestionAsk(ctx, task, decision.ID, action.Seq, question, action.Options)
	if err != nil {
		return err
	}
	// 提问就是「等人回话」：任务头与待办一致，停在待审核。
	if decision.TriggerKind == RouterTriggerUserMessage {
		s.markTurnTaskPending(ctx, task.ID)
	}
	// 活动事件只喂详情时间线；看板卡片上的「等你回答」徽标靠 task.updated。
	s.notifyTaskCard(ctx, task.ID)
	if s.cardNotifier != nil {
		notice := CardNotice{
			ID: "ask-" + ask.ID, Kind: CardKindAsk,
			RootID: task.RootID, TaskID: task.ID, TaskTitle: taskTitle(task), TaskNumber: task.TaskNumber,
			QuestionID: ask.ID, Prompt: question, Options: routeOptionLabels(action.Options),
		}
		if err := s.cardNotifier.NotifyCard(ctx, notice); err != nil {
			log.Printf("[kanban/cards] ask %s: %v", notice.ID, err)
		}
	}
	return nil
}

// routeLaunchGuards 串行化同一 (decision.ID, action.Seq) 的整段启动判定：
// 证据检查 → Begin → 外部启动 → Mark。只有逐键串行才能保证两个并发调用者里
// 恰好一个真正交付启动；sqlite 的 SetMaxOpenConns(1) 只串行化单条语句，管不到
// 这一整段读取-判断-写入窗口。
//
// 为什么是包级 registry 而不是 Service 字段：ActivityServiceForRoot 每次都新建
// 实例，并发回合可能落在不同实例上，锁必须跨实例共享。键是决策 ID（UUID）+ seq，
// 跨账户共用也无冲突。
//
// 边界：这是**进程内**去重，恰好匹配「每个节点一个 mindfs 进程」的部署。多进程
// 同时消费同一账户（例如两个进程直连同一个 sqlite 库）不在保证范围内；跨进程
// 并发仍可能出现重复交付。
var routeLaunchGuards = struct {
	mu    sync.Mutex
	locks map[string]*workflowFinishLock
}{locks: map[string]*workflowFinishLock{}}

// applyRouteMessageAgent 把 Router 改写后的任务描述交给内置单节点 Workflow。
// 用户原话已经作为留言显示在对话流里，Agent 节点收到的是 Router 结构化的
// brief 正文（写进 Runflow 快照的节点 prompt）。
//
// G-WTQ 退役：无占位行的决策（新运行时）走结构化启动——不创建占位回复行，
// 启动/存活证据在启动账本 + 确定性 Run；带 PlaceholderActivityID 的旧触发
// 路径继续走兼容路径。
func (s *ActivityService) applyRouteMessageAgent(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	userAct *TaskActivity,
	state *routeApplyState,
	action RouterAction,
) error {
	body := strings.TrimSpace(action.Body)
	if body == "" {
		return errors.New("message_agent body required")
	}
	if strings.TrimSpace(decision.PlaceholderActivityID) != "" {
		return s.applyRouteMessageAgentLegacy(ctx, decision, task, userAct, state, action, body)
	}
	triggerActivityID := routeUserActivityID(userAct)
	return s.dispatchRouteLaunchStructured(ctx, decision, action, func(runID string) error {
		return s.beginBuiltInTurnStructured(ctx, task, body, triggerActivityID, activityTurnSelection(userAct), runID)
	})
}

// applyRouteMessageAgentLegacy 是旧运行时兼容路径：只服务带 PlaceholderActivityID
// 的决策（router_instruction_recovery 等旧触发路径）。占位行仍承载路由字段、
// 失败写回与「已启动」证据。
func (s *ActivityService) applyRouteMessageAgentLegacy(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	userAct *TaskActivity,
	state *routeApplyState,
	action RouterAction,
	body string,
) error {
	act, err := s.ensureRouteLaunchActivity(ctx, task, decision, action, state, CommentWorkflowChoiceDisabled)
	if err != nil {
		return err
	}
	if _, err := s.markRouteReply(ctx, decision, userAct, act, action); err != nil {
		return err
	}
	triggerActivityID := routeUserActivityID(userAct)
	if triggerActivityID == "" {
		triggerActivityID = act.ID
	}
	begun, err := s.dispatchRouteLaunchOnce(ctx, decision, action, func() (*TaskActivity, error) {
		return s.beginBuiltInRun(ctx, task, body, triggerActivityID, act, CommentWorkflowChoiceDisabled, activityTurnSelection(userAct))
	})
	if err != nil {
		return err
	}
	return routeTurnStarted(begun, "message_agent")
}

// applyRouteRunWorkflow 用 Router 指定的 workflow/版本起 Run，不再经过
// recommender —— Router 已经做过选型，再挑一次会覆盖它的决定。
//
// G-WTQ 退役：无占位行的决策（新运行时）走结构化启动（见 applyRouteMessageAgent）。
func (s *ActivityService) applyRouteRunWorkflow(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	userAct *TaskActivity,
	state *routeApplyState,
	action RouterAction,
) error {
	if strings.TrimSpace(decision.PlaceholderActivityID) != "" {
		return s.applyRouteRunWorkflowLegacy(ctx, decision, task, userAct, state, action)
	}
	return s.dispatchRouteLaunchStructured(ctx, decision, action, func(runID string) error {
		// 版本解析只属于真正启动：重放时若已交付过 Run，不再让一次已失效的
		// workflow/version 解析把重放挡成失败。
		version, err := s.resolveRouteWorkflowVersion(ctx, task, action)
		if err != nil {
			return err
		}
		return s.beginRunflowVersionStructured(ctx, task, version, routeUserActivityID(userAct), action.SessionMode, runID)
	})
}

// applyRouteRunWorkflowLegacy 是旧运行时兼容路径（见 applyRouteMessageAgentLegacy）：
// 占位行仍承载路由字段与启动前失败的写回。failed 不算启动证据，账本仍是
// pending 意图，重放仍可重试。
func (s *ActivityService) applyRouteRunWorkflowLegacy(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	userAct *TaskActivity,
	state *routeApplyState,
	action RouterAction,
) error {
	act, err := s.ensureRouteLaunchActivity(ctx, task, decision, action, state, CommentWorkflowChoiceEmpty)
	if err != nil {
		return err
	}
	if _, err := s.markRouteReply(ctx, decision, userAct, act, action); err != nil {
		return err
	}
	begun, err := s.dispatchRouteLaunchOnce(ctx, decision, action, func() (*TaskActivity, error) {
		// 版本解析只属于真正启动：重放时若已交付过 Run，不再让一次已失效的
		// workflow/version 解析把重放挡成失败。
		version, err := s.resolveRouteWorkflowVersion(ctx, task, action)
		if err != nil {
			return nil, err
		}
		triggerActivityID := routeUserActivityID(userAct)
		if triggerActivityID == "" {
			triggerActivityID = act.ID
		}
		return s.beginRunflowVersion(ctx, task, version, triggerActivityID, act, action.SessionMode)
	})
	if err != nil {
		// 启动前就失败（版本解析、pre-run 守卫返回 nil,err 等）时，刚建出的 pending
		// 旁白不能永久留在对话里：写回失败原因。failed 不算启动证据，账本仍是
		// pending 意图，重放仍可重试。
		if act != nil && act.Status == ActivityStatusPending {
			s.failActivity(ctx, act, err)
		}
		return err
	}
	return routeTurnStarted(begun, "run_workflow")
}

// 结算事件可能只携带已消费的留言 ID；从原用户决策恢复，不另写活动行。
func (s *ActivityService) routeMessageAnchor(ctx context.Context, d *RouterDecision, task Task) (*TaskActivity, error) {
	if d.UserMessage != nil {
		return messageAnchorActivity(d.UserMessage, task), nil
	}
	id := strings.TrimSpace(d.UserActivityID)
	if id == "" {
		return nil, nil
	}
	record, ok, err := lookupRouterUserMessage(ctx, s.tasks.db, task.ID, id)
	if err != nil {
		return nil, err
	}
	if ok {
		return messageAnchorActivity(&RouterUserMessage{
			ID: record.ID, Body: record.Body, At: record.At,
			WorkflowChoice: record.WorkflowChoice, WorkflowVersionID: record.WorkflowVersionID,
		}, task), nil
	}
	legacy, err := s.activities.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if legacy.TaskID != task.ID || legacy.RootID != task.RootID {
		return nil, ErrActivityNotFound
	}
	return legacy, nil
}
