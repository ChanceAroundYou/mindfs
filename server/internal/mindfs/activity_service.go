package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Task 5 (Phase 2): ActivityService 把「用户留言」翻译成「Runflow + Agent 回复」。
//
// 与计划 sketch 的差异（都是本仓库的现实约束，不是取舍）：
//   - 计划里的 WorkflowStore.CreateRun/Execute 不存在：workflow 版本在控制面
//     WorkflowStore，运行记录却是数据面的 TaskStore 记录（runflows 表），
//     由既有 workflow driver 推进。所以这里 Resolve 版本用 WorkflowStore，
//     CreateRunflowAndSetEngine 用 TaskStore，执行交给注入的
//     ActivityWorkflowExecutor 端口；没有端口时 Agent 回复停在 pending，由
//     运行层通过 OnRunflowFailed/OnRunflowCompleted 回报终态。
//   - 计划里的 StreamHub 住在 api 包（mindfs 不能反向 import），广播用
//     ActivityBroadcaster 接口注入，Task 7 再接 WebSocket。
//   - 计划里的 ActivityService 直接持有 sessionManager；本仓库的 workflow
//     Agent 节点由 WorkflowNodeRunner 端口执行，不需要也不应该在这里再持有一份。
//
// 顺序约束：先落 Agent 回复（pending）再建 Run。Run 建失败时回复转 failed 并
// 带上错误；反过来会出现「跑起来了但对话流里看不见」的隐藏执行。

// ErrEmptyActivityBody 表示用户提交了空留言。API 层按文案映射 400。
var ErrEmptyActivityBody = errors.New("body cannot be empty")

// CreateUserActivity 创建用户留言，并按 workflow_choice 产生 Agent 回复：
//   - empty：推荐/默认一个已发布 workflow，创建 Runflow；
//   - specified：使用调用方指定的 workflow 版本，创建 Runflow；
//   - disabled：不建 Run，只留一条 pending 的 Agent 回复给直连执行路径。
//
// 返回值是（用户活动, Agent 活动, error）。空留言返回 ErrEmptyActivityBody。
func (s *ActivityService) CreateUserActivity(
	ctx context.Context,
	taskID string,
	body string,
	workflowChoice string,
	workflowVersionID *string,
) (*TaskActivity, *TaskActivity, error) {
	return s.CreateUserActivityWithAgent(ctx, taskID, body, workflowChoice, workflowVersionID, "")
}

// CreateUserActivityWithAgent 在 CreateUserActivity 之上带一个「本轮显式选择的
// Agent」。选择随留言落到 payload_json，Router 后台改道（message_agent）时仍能
// 拿到同一个值；空值表示沿用主会话既有 Agent。
func (s *ActivityService) CreateUserActivityWithAgent(
	ctx context.Context,
	taskID string,
	body string,
	workflowChoice string,
	workflowVersionID *string,
	agent string,
) (*TaskActivity, *TaskActivity, error) {
	return s.CreateUserActivityWithSelection(ctx, taskID, body, workflowChoice, workflowVersionID, TurnSelection{Agent: agent})
}

// CreateUserActivityWithSelection 记录本轮显式选择的 Agent、模型与执行档位。
// 它们跟着留言落到 payload_json：Router 后台改道、排队留言稍后派发时仍能拿到
// 同一份选择；空值表示沿用 RouterConfig / 主会话既有配置。
func (s *ActivityService) CreateUserActivityWithSelection(
	ctx context.Context,
	taskID string,
	body string,
	workflowChoice string,
	workflowVersionID *string,
	selection TurnSelection,
) (*TaskActivity, *TaskActivity, error) {
	if s == nil || s.tasks == nil || s.activities == nil {
		return nil, nil, errors.New("activity service not configured")
	}
	if strings.TrimSpace(body) == "" {
		return nil, nil, ErrEmptyActivityBody
	}
	task, err := s.tasks.GetTask(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	choice, err := normalizeWorkflowChoice(workflowChoice)
	if err != nil {
		return nil, nil, err
	}
	userAct, err := s.insertUserActivity(ctx, task, body, choice, workflowVersionOf(choice, workflowVersionID), "", "", selection)
	if err != nil {
		return nil, nil, err
	}
	return s.dispatchUserActivity(ctx, task, userAct)
}

// workflowVersionOf 只在 specified 时把版本写到留言行上；其余选择带版本没有意义。
func workflowVersionOf(choice string, versionID *string) string {
	if choice != CommentWorkflowChoiceSpecified || versionID == nil {
		return ""
	}
	return strings.TrimSpace(*versionID)
}

// QueueUserActivity 落一条「先不执行」的用户留言（新建任务勾掉「立即执行」）。
//
// 与 CreateUserActivity 的区别只在**不派发**：留言以 queued 状态进入对话流，
// 任务停在「待开始」；之后 RunNow 调 DispatchQueuedUserActivity 再交给 Router。
func (s *ActivityService) QueueUserActivity(ctx context.Context, taskID, body, choice string, versionID *string) (*TaskActivity, error) {
	return s.QueueUserActivityWithAgent(ctx, taskID, body, choice, versionID, "")
}

// QueueUserActivityWithAgent 带「本轮显式选择的 Agent」；新建任务面板传值时走这里。
func (s *ActivityService) QueueUserActivityWithAgent(ctx context.Context, taskID, body, choice string, versionID *string, agent string) (*TaskActivity, error) {
	return s.QueueUserActivityWithSelection(ctx, taskID, body, choice, versionID, TurnSelection{Agent: agent})
}

// QueueUserActivityWithSelection 带「本轮显式选择的 Agent / 模型」；新建任务
// 面板传值时走这里。选择随 queued 留言落库，RunNow 派发时从 payload 恢复。
func (s *ActivityService) QueueUserActivityWithSelection(ctx context.Context, taskID, body, choice string, versionID *string, selection TurnSelection) (*TaskActivity, error) {
	if s == nil || s.tasks == nil || s.activities == nil {
		return nil, errors.New("activity service not configured")
	}
	if strings.TrimSpace(body) == "" {
		return nil, ErrEmptyActivityBody
	}
	task, err := s.tasks.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	normalized, err := normalizeWorkflowChoice(choice)
	if err != nil {
		return nil, err
	}
	return s.insertUserActivity(ctx, task, body, normalized, workflowVersionOf(normalized, versionID), ActivityStatusQueued, "", selection)
}

// DispatchQueuedUserActivity 把最早一条排队留言交给 Router（RunNow 的实现）。
// 没有排队留言时是幂等空操作；两个「立即执行」同时到达时只有一个能领走留言。
//
// 新运行时的「先不执行」留言带 deferred 标记存在 message_queue（taskmsg: 键）：
// 这里清标后调度，落库 CAS 保证并发 RunNow 只有一个派发成功。迁移期存量任务
// 的排队留言仍在 task_activities（comment: 键），走旧领取路径。
func (s *ActivityService) DispatchQueuedUserActivity(ctx context.Context, taskID string) (*TaskActivity, *TaskActivity, error) {
	if s == nil || s.tasks == nil || s.activities == nil {
		return nil, nil, errors.New("activity service not configured")
	}
	taskID = strings.TrimSpace(taskID)
	task, err := s.tasks.GetTask(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	dispatched, err := s.dispatchDeferredTaskMessage(ctx, task)
	if err != nil || dispatched {
		return nil, nil, err
	}
	userAct, err := s.activities.ClaimFirstQueuedUserMessage(ctx, taskID)
	if errors.Is(err, ErrActivityNotFound) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	s.broadcastUpdated(userAct, map[string]any{"status": ""})
	return s.dispatchUserActivity(ctx, task, userAct)
}

// dispatchDeferredTaskMessage 派发任务里最早一条带 deferred 标记的消息。
// 返回 true 表示这次调用领走并调度了它（Router 不可用不算失败：标记已清，
// 恢复扫描稍后会重试调度）。没有可派发消息时返回 (false, nil)。
func (s *ActivityService) dispatchDeferredTaskMessage(ctx context.Context, task Task) (bool, error) {
	messages, err := s.tasks.MessageQueue().ListPendingForTarget(ctx, MessageTarget{
		TaskID: task.ID,
		Kind:   MessageTargetRouter,
	})
	if err != nil {
		return false, err
	}
	for _, msg := range messages {
		if !isTaskMessageKey(msg.IdempotencyKey) {
			continue
		}
		payload, err := decodeTaskMessagePayload(msg.PayloadJSON)
		if err != nil || !payload.Deferred {
			continue
		}
		state, err := s.tasks.ProjectCutover().ResolveTask(ctx, task.RootID, task.ID)
		if err != nil {
			return false, err
		}
		updated, err := s.tasks.MessageQueue().claimDeferredMessage(ctx, msg.ID, func(current taskMessagePayload) error {
			if state.Owner == ProjectCutoverSideProject {
				return validateDeferredProjectSelection(ctx, s.tasks, msg, current)
			}
			return nil
		})
		if err != nil {
			return false, err
		}
		if updated == "" {
			// 已被并发 RunNow 清标或已消费：换下一条。
			continue
		}
		msg.PayloadJSON = updated
		if err := s.scheduleTaskMessage(ctx, task, msg); err != nil && !errors.Is(err, ErrRouterUnavailable) {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

// insertUserActivity 校验并落一条用户留言，统一负责广播。
// status 只有排队的首条留言用 queued，其余留言留空。
func (s *ActivityService) insertUserActivity(
	ctx context.Context,
	task Task,
	body string,
	choice string,
	versionID string,
	status, replyToID string,
	selection TurnSelection,
) (*TaskActivity, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return nil, ErrEmptyActivityBody
	}
	userAct := &TaskActivity{
		ID:                newID("act"),
		TaskID:            task.ID,
		RootID:            task.RootID,
		Type:              ActivityTypeUserMessage,
		Role:              RoleUser,
		Body:              body,
		WorkflowChoice:    choice,
		WorkflowVersionID: versionID,
		Status:            status,
	}
	// 显式 Agent / 模型 / 档位选择存在 payload_json：它跟着留言走，Router 改道后
	// 仍能读到。没有选择就不写，保持普通留言的 payload 为空。
	selection = selection.normalized()
	payload := map[string]string{}
	if selection.Agent != "" {
		payload["agent"] = selection.Agent
	}
	if selection.Model != "" {
		payload["model"] = selection.Model
	}
	if selection.Effort != "" {
		payload["effort"] = selection.Effort
	}
	if selection.FastService != "" {
		payload["fast_service"] = selection.FastService
	}
	if selection.Mode != "" {
		payload["mode"] = selection.Mode
	}
	if len(payload) > 0 {
		if encoded, err := json.Marshal(payload); err == nil {
			userAct.PayloadJSON = string(encoded)
		}
	}
	userAct.ReplyToID = replyToID
	userAct.Hidden = replyToID != ""
	if err := s.activities.persistUserInstruction(ctx, userAct); err != nil {
		return nil, err
	}
	s.broadcastCreated(userAct)
	return userAct, nil
}

// OnRunflowFailed moves the agent reply linked to runID to failed and keeps
// the error visible in the summary (Review Focus #3).
func (s *ActivityService) OnRunflowFailed(ctx context.Context, runID, errMsg string) error {
	errMsg = strings.TrimSpace(errMsg)
	if errMsg == "" {
		errMsg = "unknown error"
	}
	return s.finishByRunID(ctx, runID, ActivityStatusFailed, errMsg)
}

// OnRunflowCompleted moves the agent reply linked to runID to completed.
func (s *ActivityService) OnRunflowCompleted(ctx context.Context, runID, summary string) error {
	return s.finishByRunID(ctx, runID, ActivityStatusCompleted, summary)
}

func (s *ActivityService) finishByRunID(ctx context.Context, runID, status, summary string) error {
	if s == nil || s.activities == nil {
		return errors.New("activity service not configured")
	}
	activity, err := s.activities.ActivityByRunID(ctx, runID)
	if err != nil {
		return err
	}
	if err := s.activities.UpdateStatus(ctx, activity.ID, status, &summary); err != nil {
		return err
	}
	activity.Status = status
	activity.Summary = summary
	// UpdateStatus 在库里写 completed_at；重读一次把它带进广播，前端实时排序
	// 才能和刷新后的服务端顺序一致。
	if updated, loadErr := s.activities.Get(ctx, activity.ID); loadErr == nil {
		activity = updated
	}
	s.broadcastUpdated(activity, activityStatusChanges(activity, status, summary))
	return nil
}

// finishActivityByID 是直连路径的终态回写（直连没有 RunID）。
func (s *ActivityService) finishActivityByID(ctx context.Context, id, status, summary string) error {
	if s == nil || s.activities == nil {
		return errors.New("activity service not configured")
	}
	if err := s.activities.UpdateStatus(ctx, id, status, &summary); err != nil {
		return err
	}
	activity, err := s.activities.Get(ctx, id)
	if err != nil {
		return err
	}
	s.broadcastUpdated(activity, activityStatusChanges(activity, status, summary))
	return nil
}

// failActivity writes a failure back onto the agent reply. Failures here are
// deliberate state, so the message survives even when the run cannot start.
func (s *ActivityService) failActivity(ctx context.Context, activity *TaskActivity, cause error) {
	summary := strings.TrimSpace(cause.Error())
	_ = s.activities.UpdateStatus(ctx, activity.ID, ActivityStatusFailed, &summary)
	activity.Status = ActivityStatusFailed
	activity.Summary = summary
	// 调用方持有同一个占位指针（CreateUserActivity 会把它返回给上层），所以先
	// 就地更新；重读只用于把库里的 completed_at 带进广播。
	broadcast := activity
	if updated, loadErr := s.activities.Get(ctx, activity.ID); loadErr == nil {
		activity.CompletedAt = updated.CompletedAt
		broadcast = updated
	}
	s.broadcastUpdated(broadcast, activityStatusChanges(broadcast, ActivityStatusFailed, summary))
}

// activityStatusChanges 是状态变更广播的载荷。终态要带上 completed_at：
// 前端按它排序，丢了它实时顺序就会退回到创建时间，与刷新后的顺序分叉。
func activityStatusChanges(activity *TaskActivity, status, summary string) map[string]any {
	changes := map[string]any{"status": status, "summary": summary}
	if activityStatusTerminal(status) && !activity.CompletedAt.IsZero() {
		changes["completed_at"] = formatActivityTime(activity.CompletedAt)
	}
	return changes
}

func normalizeWorkflowChoice(choice string) (string, error) {
	switch c := strings.TrimSpace(choice); c {
	case "":
		return CommentWorkflowChoiceEmpty, nil
	case CommentWorkflowChoiceEmpty, CommentWorkflowChoiceSpecified, CommentWorkflowChoiceDisabled:
		return c, nil
	default:
		return "", fmt.Errorf("invalid workflow_choice %q", choice)
	}
}

func (s *ActivityService) broadcastCreated(activity *TaskActivity) {
	if s != nil && s.broadcaster != nil {
		s.broadcaster.ActivityCreated(activity)
	}
}

func (s *ActivityService) broadcastUpdated(activity *TaskActivity, changes map[string]any) {
	if s != nil && s.broadcaster != nil {
		s.broadcaster.ActivityUpdated(activity, changes)
	}
}

func (s *ActivityService) broadcastUpdatedByID(ctx context.Context, activityID string, changes map[string]any) {
	activity, err := s.activities.Get(ctx, activityID)
	if err != nil {
		return
	}
	s.broadcastUpdated(activity, changes)
}

// Recheck persisted execution choices before releasing a deferred message.
// Editing its body does not change the selected execution profile.
func validateDeferredProjectSelection(ctx context.Context, store *TaskStore, msg QueuedMessage, p taskMessagePayload) error {
	if msg.ID == "project-initial-"+msg.TaskID {
		event, err := loadProjectInitialSelection(ctx, store, msg.TaskID)
		if err != nil {
			return err
		}
		choice := event.Intent.Choice
		if choice == "" {
			choice = CommentWorkflowChoiceEmpty
		}
		if event.Project && event.Intent.InitialMessageID == msg.ID && choice == p.WorkflowChoice && event.Intent.VersionID == p.WorkflowVersionID && event.Intent.turnSelection() == p.selection() {
			return nil
		}
	} else if p.selection().empty() && (p.WorkflowChoice == CommentWorkflowChoiceSpecified && p.WorkflowVersionID != "" || (p.WorkflowChoice == "" || p.WorkflowChoice == CommentWorkflowChoiceEmpty) && p.WorkflowVersionID == "") {
		return nil
	}
	return errors.New("project task: execution selection changed; check the queued instruction before starting")
}
