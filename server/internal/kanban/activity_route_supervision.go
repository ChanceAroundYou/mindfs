package kanban

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// 监管动作的应用端（S2）。两个动作都必须幂等：运行期事件回合走「先写效果、
// 后推游标」，崩在两者之间会重放同一动作。

// ActivityNodeRetrier 是「重试失败节点」端口。Service 实现它；nil 时动作明确
// 失败而不是假装成功。
type ActivityNodeRetrier interface {
	RetryFailedWorkflowNode(ctx context.Context, rootID, taskID, nodeRunID, reason string) (NodeRun, error)
}

// SetNodeRetrier 装配监管重试端口。装配期调用一次。
func (s *ActivityService) SetNodeRetrier(r ActivityNodeRetrier) {
	if s != nil {
		s.nodeRetrier = r
	}
}

// ActivityRunResumer 是「唤醒停住的 Run」端口（S3）。Service 实现它：唤醒走
// 既有的 single-flight 入口，driver 重算 ready 节点，没有可推进的节点时无事发生。
type ActivityRunResumer interface {
	WakeWorkflowRun(ctx context.Context, rootID, taskID, cause string) error
}

// ActivityTaskMover 是暂停/恢复端口：执行层先停活、任务层再落状态都由
// Service.Pause / Service.Resume 统一负责，ActivityService 只表达意图。
type ActivityTaskMover interface {
	Pause(ctx context.Context, in MoveInput) (TaskDetail, error)
	Resume(ctx context.Context, in MoveInput) (TaskDetail, error)
}

// SetTaskMover 装配暂停/恢复端口。装配期调用一次。
func (s *ActivityService) SetTaskMover(m ActivityTaskMover) {
	if s != nil {
		s.taskMover = m
	}
}

// ActivityRunCanceller 是取消三档端口。取消会停 driver、结算回复行、清工作区
// 归属，都在 Service 上，ActivityService 只表达「该取消什么」。
type ActivityRunCanceller interface {
	CancelWorkflowNodeForRouter(ctx context.Context, rootID, taskID, nodeRunID, reason string) error
	CancelWorkflowRunForRouter(ctx context.Context, rootID, taskID, reason string) error
	CancelTaskForRouter(ctx context.Context, rootID, taskID, reason string) error
}

// SetRunCanceller 装配取消端口。装配期调用一次。
func (s *ActivityService) SetRunCanceller(c ActivityRunCanceller) {
	s.runCanceller = c
}

// SetRunResumer 装配监管唤醒端口。装配期调用一次。
func (s *ActivityService) SetRunResumer(r ActivityRunResumer) {
	if s != nil {
		s.runResumer = r
	}
}

func (s *ActivityService) applyRouteResumeRun(ctx context.Context, decision *RouterDecision, action RouterAction) error {
	// paused 任务必须先补回被暂停打断的 attempt；Service.Resume 负责这一步。
	// 非 paused 的停住 Run 仍走原来的唤醒语义（也保住单测里的唤醒端口）。
	if s.taskMover != nil && s.tasks != nil {
		if task, err := s.tasks.GetTask(ctx, decision.TaskID); err == nil && task.Status == StatusPaused {
			if _, err := s.taskMover.Resume(ctx, MoveInput{RootID: decision.RootID, TaskID: decision.TaskID, Reason: supervisionResumeReason}); err != nil {
				return fmt.Errorf("resume run: %w", err)
			}
			return nil
		}
	}
	if s.runResumer == nil {
		return errors.New("resume_run is not available: run resumer not configured")
	}
	if err := s.runResumer.WakeWorkflowRun(ctx, decision.RootID, decision.TaskID, supervisionResumeReason); err != nil {
		return fmt.Errorf("resume run: %w", err)
	}
	return nil
}

// applyRouteEscalate 把「机器停手」交给用户：一条可见系统说明 + 任务放回
// waiting_user。**不取消 Run** —— 用户裁定（B8-2）由用户接手，而不是替他把
// 正在跑的东西砍掉。effect ID 由决策 + seq 确定，重放只会命中同一行。
func (s *ActivityService) applyRouteEscalate(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	body := strings.TrimSpace(action.Body)
	if body == "" {
		return errors.New("escalate summary required")
	}
	activity := &TaskActivity{
		ID:     "route-escalate:" + decision.ID + ":" + strconv.Itoa(action.Seq),
		TaskID: decision.TaskID, RootID: task.RootID,
		Type: ActivityTypeAttention, Author: "system", Role: "system",
		Status: ActivityStatusCompleted,
		// 把决定权交回用户：需要人接手，标 warning，并且必须出卡片。
		Severity: ActivitySeverityWarning,
		Class:    ActivityClassNeedsYou,
		Body:     body,
	}
	if _, err := s.applyVisibleSystemRow(ctx, activity); err != nil {
		return err
	}
	return s.parkTaskWaitingUser(ctx, decision.TaskID)
}

// applyRouteCancelNode 取消一个节点。取消保留 worktree 与会话，下游按跳过语义
// 收敛；任务不因此进入终态。
func (s *ActivityService) applyRouteCancelNode(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	if s.runCanceller == nil {
		return errors.New("cancel_node is not available: run canceller not configured")
	}
	nodeRunID := strings.TrimSpace(action.NodeRunID)
	if nodeRunID == "" {
		return errors.New("cancel_node: node_run_id required")
	}
	nodeID := strings.TrimSpace(action.Reason)
	if err := s.runCanceller.CancelWorkflowNodeForRouter(ctx, decision.RootID, decision.TaskID, nodeRunID, cancelReasonOf(action)); err != nil {
		return fmt.Errorf("cancel node %s: %w", nodeRunID, err)
	}
	return s.noteCancel(ctx, decision, task, action, "节点 "+nodeID)
}

// applyRouteCancelRun 是旧动作名，语义已统一为 pause：停活不取消任务。
func (s *ActivityService) applyRouteCancelRun(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	if s.taskMover == nil {
		if s.runCanceller == nil {
			return errors.New("cancel_run is not available: task mover not configured")
		}
		if err := s.runCanceller.CancelWorkflowRunForRouter(ctx, decision.RootID, decision.TaskID, cancelReasonOf(action)); err != nil {
			return fmt.Errorf("cancel run: %w", err)
		}
		return s.notePause(ctx, decision, task, action, "本轮执行")
	}
	if _, err := s.taskMover.Pause(ctx, MoveInput{RootID: decision.RootID, TaskID: decision.TaskID, Reason: cancelReasonOf(action)}); err != nil {
		return fmt.Errorf("pause run: %w", err)
	}
	return s.notePause(ctx, decision, task, action, "本轮执行")
}

// applyRoutePauseRun / applyRoutePauseTask 都落到 Service.Pause：先打断执行层，
// 再写 paused。run 与 task 在对话模型里是同一轮执行，两个名字只为兼容旧提示。
func (s *ActivityService) applyRoutePauseRun(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	return s.applyRoutePauseTask(ctx, decision, task, action)
}

func (s *ActivityService) applyRoutePauseTask(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	if s.taskMover == nil {
		return errors.New("pause_task is not available: task mover not configured")
	}
	if _, err := s.taskMover.Pause(ctx, MoveInput{RootID: decision.RootID, TaskID: decision.TaskID, Reason: cancelReasonOf(action)}); err != nil {
		return fmt.Errorf("pause task: %w", err)
	}
	return s.notePause(ctx, decision, task, action, "任务执行")
}

func (s *ActivityService) applyRouteResumeTask(ctx context.Context, decision *RouterDecision, action RouterAction) error {
	if s.taskMover == nil {
		return errors.New("resume_task is not available: task mover not configured")
	}
	if _, err := s.taskMover.Resume(ctx, MoveInput{RootID: decision.RootID, TaskID: decision.TaskID, Reason: supervisionResumeReason}); err != nil {
		return fmt.Errorf("resume task: %w", err)
	}
	return nil
}

// applyRouteCancelTask 把任务收成 cancelled（终态）。
func (s *ActivityService) applyRouteCancelTask(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	if s.runCanceller == nil {
		return errors.New("cancel_task is not available: run canceller not configured")
	}
	if err := s.runCanceller.CancelTaskForRouter(ctx, decision.RootID, decision.TaskID, cancelReasonOf(action)); err != nil {
		return fmt.Errorf("cancel task: %w", err)
	}
	return s.noteCancel(ctx, decision, task, action, "任务")
}

// notePause 把暂停原因落成一条用户可见的系统行（paused 是中间态，提示可 resume）。
func (s *ActivityService) notePause(ctx context.Context, decision *RouterDecision, task Task, action RouterAction, target string) error {
	activity := &TaskActivity{
		ID:     "route-pause:" + decision.ID + ":" + strconv.Itoa(action.Seq),
		TaskID: decision.TaskID, RootID: task.RootID,
		Type: ActivityTypeAttention, Author: "system", Role: "system",
		Status: ActivityStatusCompleted,
		Class:  ActivityClassDiagnostic,
		Body:   "已暂停" + target + "；发送消息或 resume 可继续。",
	}
	_, err := s.applyVisibleSystemRow(ctx, activity)
	return err
}

// noteCancel 把取消原因落成一条用户可见的系统行。effect ID 由决策 + seq 确定，
// 重放只会命中同一行。
func (s *ActivityService) noteCancel(ctx context.Context, decision *RouterDecision, task Task, action RouterAction, target string) error {
	body := "已取消" + target
	if reason := cancelReasonOf(action); reason != "" {
		body += "：" + reason
	}
	activity := &TaskActivity{
		ID:     "route-cancel:" + decision.ID + ":" + strconv.Itoa(action.Seq),
		TaskID: decision.TaskID, RootID: task.RootID,
		Type: ActivityTypeAttention, Author: "system", Role: "system",
		Status: ActivityStatusCompleted,
		Class:  ActivityClassDiagnostic,
		Body:   body,
	}
	_, err := s.applyVisibleSystemRow(ctx, activity)
	return err
}

// cancelReasonOf 取模型给的取消原因（工具把它放在 body，节点 id 放在 reason）。
func cancelReasonOf(action RouterAction) string {
	return truncateRouterText(strings.TrimSpace(action.Body), supervisionSummaryLimit)
}

// applyVisibleSystemRow 落一条用户可见的系统行；返回是否真的新建。运行期动作
// 的 effect ID 是确定的，InsertOrIgnore 让重放变成同一行的空操作。
func (s *ActivityService) applyVisibleSystemRow(ctx context.Context, activity *TaskActivity) (bool, error) {
	if activity == nil {
		return false, errors.New("activity required")
	}
	created, err := s.activities.InsertOrIgnore(ctx, activity)
	if err != nil {
		return false, err
	}
	if created {
		s.broadcastCreated(activity)
	}
	return created, nil
}

// parkTaskWaitingUser 把仍停在执行/失败态的任务放回待审核；已是待审核、终态
// 或暂停的任务不改（暂停是操作员状态）。
func (s *ActivityService) parkTaskWaitingUser(ctx context.Context, taskID string) error {
	task, err := s.tasks.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	switch task.Status {
	case StatusWaitingUser, StatusCancelled, StatusSuccess, StatusPaused:
		return nil
	}
	return s.tasks.UpdateTaskStatus(ctx, taskID, StatusWaitingUser, false)
}

func (s *ActivityService) applyRouteRetryNode(ctx context.Context, decision *RouterDecision, action RouterAction) error {
	if s.nodeRetrier == nil {
		return errors.New("retry_node is not available: node retrier not configured")
	}
	nodeRunID := strings.TrimSpace(action.NodeRunID)
	if nodeRunID == "" {
		return errors.New("retry_node: node_run_id required")
	}
	// 账本 reason 固定为 supervisor_retry：它是「谁发起的重试」这一维度的枚举，
	// 模型的解释留在 decision.Actions 里（actions_json 本身就是审计记录）。
	if _, err := s.nodeRetrier.RetryFailedWorkflowNode(ctx, decision.RootID, decision.TaskID, nodeRunID, supervisionRetryReason); err != nil {
		return fmt.Errorf("retry node %s: %w", nodeRunID, err)
	}
	return nil
}

// notifySeverity 把决策里记录的紧急程度收成合法值；空串和未知值都按 info。
// 旧决策（没有 severity 字段）不该被画成告警色。
func notifySeverity(raw string) string {
	switch strings.TrimSpace(raw) {
	case ActivitySeverityWarning:
		return ActivitySeverityWarning
	case ActivitySeverityError:
		return ActivitySeverityError
	default:
		return ActivitySeverityInfo
	}
}

// applyRouteNotifyUser 落一条可见的系统说明。effect ID 由决策 + seq 确定，
// InsertOrIgnore 保证重放只会命中同一行。
func (s *ActivityService) applyRouteNotifyUser(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	body := strings.TrimSpace(action.Body)
	if body == "" {
		return errors.New("notify_user body required")
	}
	act := &TaskActivity{
		ID:     "route-notify:" + decision.ID + ":" + strconv.Itoa(action.Seq),
		TaskID: decision.TaskID, RootID: task.RootID,
		Type: ActivityTypeAttention, Author: "system", Role: "system",
		Status: ActivityStatusCompleted,
		// 紧急程度由 Router 决策时指定；旧决策没有这一项，按 info 处理。
		// notify_user 是 Router 主动要求用户看的内容，属 needs_you 层。
		Severity: notifySeverity(action.Severity),
		Class:    ActivityClassNeedsYou,
		Body:     body,
	}
	created, err := s.activities.InsertOrIgnore(ctx, act)
	if err != nil {
		return err
	}
	if created && s.broadcaster != nil {
		s.broadcaster.ActivityCreated(act)
	}
	return nil
}

// supervisionDirectRetrySummary 是旧回复被结算时写给用户的说明。它解释「这一轮
// 为什么没有结果」，但不把责任推给用户。
const supervisionDirectRetrySummary = "这一轮直连回复卡住了（会话已空闲但回合没收尾），已自动重开一轮。"

// supervisionDirectAbandonSummary 是 Router 对卡住的直连回合作出非重试决定时
// 写给用户的说明（G-ZM P1.2）。行在那里不标失败是假活，最终会一直挂着。
const supervisionDirectAbandonSummary = "这一轮直连回复卡住了（会话已空闲但回合没收尾），本轮未自动重开，请在任务里再说一句或点重试。"

// finishPendingForDirectTurn 结算一条被 direct_stalled 监管回合放弃的直连回复行
// （G-ZM P1.2）：Router 选了 silent/escalate/notify 等非 retry_direct 动作时，
// 旧行不能留 pending/running 僵尸。条件更新只认仍停在 pending/running、`run_id=”`
// 且属于本任务的直连回复行；行已被别的路径结算时是空操作。
func (s *ActivityService) finishPendingForDirectTurn(ctx context.Context, taskID, activityID string) error {
	if s == nil || s.activities == nil {
		return errors.New("activity service not configured")
	}
	taskID = strings.TrimSpace(taskID)
	activityID = strings.TrimSpace(activityID)
	if taskID == "" || activityID == "" {
		return errors.New("finishPendingForDirectTurn: task and activity id required")
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := s.activities.db.ExecContext(ctx, `
UPDATE task_activities SET status=?, summary=?, updated_at=?, completed_at=?
WHERE id=? AND task_id=? AND type=? AND role=? AND status IN (?,?)
  AND COALESCE(run_id,'')=''`,
		ActivityStatusFailed, supervisionDirectAbandonSummary, nowStr, nowStr,
		activityID, taskID, ActivityTypeAgentReply, RoleAgent, ActivityStatusPending, ActivityStatusRunning)
	if err != nil {
		return err
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if updated > 0 {
		s.broadcastUpdatedByID(ctx, activityID, map[string]any{
			"status":  ActivityStatusFailed,
			"summary": supervisionDirectAbandonSummary,
			"body":    "",
		})
		_ = s.activities.ClearBody(ctx, activityID)
	}
	return nil
}

// recordRejectedInspectionAction 把巡检回合里被闸门拒掉的动作折成一条可见系统
// 说明。巡检没有来源留言，被拒之后整轮只会 failed 在日志里 —— 用户侧什么也
// 看不到，也就无从判断「系统发现了问题、但没权限动」。
//
// 口径：只说明「想做什么 + 为什么没做成」，不假装做过、不写进任务结论。
// effect ID 由决策 + seq 确定，重放只命中同一行。
func (s *ActivityService) recordRejectedInspectionAction(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	action RouterAction,
) error {
	if s == nil || s.activities == nil || decision == nil {
		return errors.New("activity service not configured")
	}
	body := fmt.Sprintf("巡检回合未能执行 `%s`：这类动作需要一条用户留言作为来源（回复归属、证据与投递目标都绑在它上面），本轮是系统自己发现的现场，没有来源留言。需要推进请先在任务里说一句，或让 Router 用提问卡征得你的意见。", action.Kind)
	act := &TaskActivity{
		ID:     "route-rejected:" + decision.ID + ":" + strconv.Itoa(action.Seq),
		TaskID: decision.TaskID, RootID: task.RootID,
		Type: ActivityTypeAttention, Author: "system", Role: "system",
		Status: ActivityStatusCompleted,
		// 系统发现了问题却没权限动：这是自愈链上的诊断，不是任务失败，
		// 也不该长期霸占卡片；详情页折在「诊断」里。
		Severity: ActivitySeverityWarning,
		Class:    ActivityClassDiagnostic,
		Body:     body,
	}
	created, err := s.activities.InsertOrIgnore(ctx, act)
	if err != nil {
		return err
	}
	if created {
		s.broadcastCreated(act)
	}
	return nil
}

// applyRouteRetryDirect 重开卡住的直连回合（S3-3）：
//   - 先结算停在 running 的旧回复（条件更新，重放/别人已结算都是空操作）；
//   - 再用确定性 ID `direct-retry:<decision>` 插一条新的待回复行；
//   - 最后用原始用户留言跑一轮直连。
//
// 幂等：重放先看新行在不在。pending 说明上次崩在「插入后、开跑前」，补跑；
// running/completed/failed 说明回合已经（或正在）跑，直接返回。
func (s *ActivityService) applyRouteRetryDirect(ctx context.Context, decision *RouterDecision, task Task, userAct *TaskActivity, action RouterAction) error {
	activityID := strings.TrimSpace(action.NodeRunID)
	if activityID == "" {
		return errors.New("retry_direct: stalled reply id required")
	}
	if s.directExecutor == nil {
		return errors.New("retry_direct is not available: direct executor not configured")
	}
	if userAct == nil || strings.TrimSpace(userAct.Body) == "" {
		return errors.New("retry_direct: originating user message is empty")
	}
	retryID := "direct-retry:" + decision.ID
	existing, err := s.activities.Get(ctx, retryID)
	if err == nil && existing != nil && existing.Status != ActivityStatusPending {
		return nil
	}
	if err != nil && !errors.Is(err, ErrActivityNotFound) {
		return err
	}
	if updated, changed, settleErr := s.activities.SettleOrphanReply(ctx, activityID, supervisionDirectRetrySummary); settleErr != nil {
		return fmt.Errorf("settle stalled reply %s: %w", activityID, settleErr)
	} else if changed {
		s.broadcastUpdatedByID(ctx, updated.ID, map[string]any{
			"status":  ActivityStatusCancelled,
			"summary": supervisionDirectRetrySummary,
			"body":    "",
		})
		// 运行中的进度正文（"步骤 i/n"）不属于终态，留着会被当成结果文案。
		_ = s.activities.ClearBody(ctx, updated.ID)
	}
	if existing != nil && existing.Status == ActivityStatusPending {
		// 上次插完新行就崩了：补跑这一轮，行本身已经在。
		s.runTurn(ctx, func(turnCtx context.Context) {
			s.executeDirectActivityWithSelection(turnCtx, existing, task, userAct.Body, activityTurnSelection(userAct))
		})
		return nil
	}
	retry := &TaskActivity{
		ID:               retryID,
		TaskID:           decision.TaskID,
		RootID:           task.RootID,
		Type:             ActivityTypeAgentReply,
		Role:             RoleAgent,
		Status:           ActivityStatusPending,
		ReplyToID:        userAct.ID,
		RouterDecisionID: decision.ID,
	}
	created, err := s.activities.InsertOrIgnore(ctx, retry)
	if err != nil {
		return fmt.Errorf("insert retry reply: %w", err)
	}
	if created {
		s.broadcastCreated(retry)
	}
	s.runTurn(ctx, func(turnCtx context.Context) {
		s.executeDirectActivityWithSelection(turnCtx, retry, task, userAct.Body, activityTurnSelection(userAct))
	})
	return nil
}

// applyRouteRestoreNode 恢复一个节点：把 cancelled/unknown 状态改回 queued，
// 让它重新进入调度器跟踪。用于运维/Router 修正（如启动对账标错状态的情况）。
func (s *ActivityService) applyRouteRestoreNode(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	if s.nodeRestorer == nil {
		return errors.New("restore_node is not available: node restorer not configured")
	}
	nodeRunID := strings.TrimSpace(action.NodeRunID)
	if nodeRunID == "" {
		return errors.New("restore_node: node_run_id required")
	}
	reason := strings.TrimSpace(action.Body)
	if reason == "" {
		reason = "router restore"
	}
	return s.nodeRestorer.RestoreWorkflowNodeForRouter(ctx, decision.RootID, decision.TaskID, nodeRunID, reason)
}

// applyRouteSetNodeStatus 消除节点上的临时状态：把 cancelled/unknown/fail 定到
// 真实结论。与 restore 分开走是因为出路不同 —— restore 只会回到 queued 重排，
// 活已经干完只是结论没记下来的节点需要定成 success 才能让下游继续。
func (s *ActivityService) applyRouteSetNodeStatus(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	if s.nodeRestorer == nil {
		return errors.New("set_node_status is not available: node status setter not configured")
	}
	nodeRunID := strings.TrimSpace(action.NodeRunID)
	if nodeRunID == "" {
		return errors.New("set_node_status: node_run_id required")
	}
	reason := strings.TrimSpace(action.Body)
	if reason == "" {
		return errors.New("set_node_status: reason required")
	}
	return s.nodeRestorer.SetNodeStatusForRouter(ctx, decision.RootID, decision.TaskID, nodeRunID, action.Status, reason)
}
