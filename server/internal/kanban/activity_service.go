package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Task 5 (Phase 2): ActivityService 把「用户留言」翻译成「WorkflowRun + Agent 回复」。
//
// 与计划 sketch 的差异（都是本仓库的现实约束，不是取舍）：
//   - 计划里的 WorkflowStore.CreateRun/Execute 不存在：workflow 版本在控制面
//     WorkflowStore，运行记录却是数据面的 TaskStore 记录（workflow_runs 表），
//     由既有 workflow driver 推进。所以这里 Resolve 版本用 WorkflowStore，
//     CreateWorkflowRunAndSetEngine 用 TaskStore，执行交给注入的
//     ActivityWorkflowExecutor 端口；没有端口时 Agent 回复停在 pending，由
//     运行层通过 OnWorkflowRunFailed/OnWorkflowRunCompleted 回报终态。
//   - 计划里的 StreamHub 住在 api 包（kanban 不能反向 import），广播用
//     ActivityBroadcaster 接口注入，Task 7 再接 WebSocket。
//   - 计划里的 ActivityService 直接持有 sessionManager；本仓库的 workflow
//     Agent 节点由 WorkflowNodeRunner 端口执行，不需要也不应该在这里再持有一份。
//
// 顺序约束：先落 Agent 回复（pending）再建 Run。Run 建失败时回复转 failed 并
// 带上错误；反过来会出现「跑起来了但对话流里看不见」的隐藏执行。

// ErrEmptyActivityBody 表示用户提交了空留言。API 层按文案映射 400。
var ErrEmptyActivityBody = errors.New("body cannot be empty")

// CreateUserActivity 创建用户留言，并按 workflow_choice 产生 Agent 回复：
//   - empty：推荐/默认一个已发布 workflow，创建 WorkflowRun；
//   - specified：使用调用方指定的 workflow 版本，创建 WorkflowRun；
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
	userAct, err := s.insertUserActivity(ctx, task, body, choice, workflowVersionOf(choice, workflowVersionID), "", agent)
	if err != nil {
		return nil, nil, err
	}
	return s.dispatchUserActivity(ctx, task, userAct, workflowVersionID)
}

// workflowVersionOf 只在 specified 时把版本写到留言行上；其余选择带版本没有意义。
func workflowVersionOf(choice string, versionID *string) string {
	if choice != CommentWorkflowChoiceSpecified || versionID == nil {
		return ""
	}
	return strings.TrimSpace(*versionID)
}

// CreateUserReply 把外部通道（飞书卡片等）上的回答写成一条绑定的用户留言，
// 再走与手打留言完全相同的派发路径。
//
// 为什么不是「直接改提问卡」：提问卡只是一轮对话里的一句 Agent 回话，真正
// 让任务继续的是下一条用户留言。把它写成普通留言，Router、会话、活动流看到的
// 与用户在网页上打字完全一样，不需要第二条执行链路。
//
// 幂等与陈旧：同一张卡重复投递命中已有留言（返回同一条）；提问已经收口
// （网页上答过、或另一张卡先答了）时返回 ErrQuestionAlreadyAnswered，
// 不留下任何痕迹。
func (s *ActivityService) CreateUserReply(
	ctx context.Context,
	taskID, body, replyToID string,
) (*TaskActivity, *TaskActivity, error) {
	if s == nil || s.tasks == nil || s.activities == nil {
		return nil, nil, errors.New("activity service not configured")
	}
	replyToID = strings.TrimSpace(replyToID)
	if replyToID == "" {
		return nil, nil, ErrActivityNotFound
	}
	task, err := s.tasks.GetTask(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	question, err := s.activities.Get(ctx, replyToID)
	if err != nil {
		return nil, nil, err
	}
	if question.TaskID != task.ID {
		return nil, nil, ErrActivityNotFound
	}
	if question.Status != ActivityStatusWaitingUser {
		return nil, nil, ErrQuestionAlreadyAnswered
	}
	if existing, err := s.activities.UserReplyForQuestion(ctx, replyToID); err == nil {
		return existing, nil, nil
	} else if !errors.Is(err, ErrActivityNotFound) {
		return nil, nil, err
	}
	userAct, err := s.insertUserActivity(ctx, task, body, CommentWorkflowChoiceEmpty, "", "", "")
	if err != nil {
		return nil, nil, err
	}
	if err := s.activities.SetReplyTo(ctx, userAct.ID, replyToID); err != nil {
		return nil, nil, err
	}
	userAct.ReplyToID = replyToID
	s.broadcastUpdated(userAct, map[string]any{"reply_to_id": replyToID})
	return s.dispatchUserActivity(ctx, task, userAct, nil)
}

// QueueUserActivity 落一条「先不执行」的用户留言（新建任务勾掉「立即执行」）。
//
// 与 CreateUserActivity 的区别只在**不派发**：留言以 queued 状态进入对话流，
// 任务停在「待开始」；之后 RunNow 调 DispatchQueuedUserActivity 再交给 Router。
func (s *ActivityService) QueueUserActivity(ctx context.Context, taskID, body, choice string, versionID *string) (*TaskActivity, error) {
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
	return s.insertUserActivity(ctx, task, body, normalized, workflowVersionOf(normalized, versionID), ActivityStatusQueued, "")
}

// DispatchQueuedUserActivity 把最早一条排队留言交给 Router（RunNow 的实现）。
// 没有排队留言时是幂等空操作；两个「立即执行」同时到达时只有一个能领走留言。
func (s *ActivityService) DispatchQueuedUserActivity(ctx context.Context, taskID string) (*TaskActivity, *TaskActivity, error) {
	if s == nil || s.tasks == nil || s.activities == nil {
		return nil, nil, errors.New("activity service not configured")
	}
	taskID = strings.TrimSpace(taskID)
	task, err := s.tasks.GetTask(ctx, taskID)
	if err != nil {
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
	// 排队时记下的工作流选择原样生效：specified 必须把版本一起带回去，
	// 否则 dispatch 会按「specified 但没版本」直接失败。
	var versionID *string
	if strings.TrimSpace(userAct.WorkflowVersionID) != "" {
		version := userAct.WorkflowVersionID
		versionID = &version
	}
	return s.dispatchUserActivity(ctx, task, userAct, versionID)
}

// insertUserActivity 校验并落一条用户留言，统一负责广播。
// status 只有排队的首条留言用 queued，其余留言留空。
func (s *ActivityService) insertUserActivity(
	ctx context.Context,
	task Task,
	body string,
	choice string,
	versionID string,
	status string,
	agent string,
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
	// 显式 Agent 选择存在 payload_json：它跟着留言走，Router 改道后仍能读到。
	// 没有选择就不写，保持普通留言的 payload 为空。
	if agent = strings.TrimSpace(agent); agent != "" {
		if encoded, err := json.Marshal(map[string]string{"agent": agent}); err == nil {
			userAct.PayloadJSON = string(encoded)
		}
	}
	if err := s.activities.Insert(ctx, userAct); err != nil {
		return nil, err
	}
	s.broadcastCreated(userAct)
	return userAct, nil
}

// workflowProgressNode resolves a node's 1-based position and display name.
// Loop internals are flattened right after their container so nested progress
// still has a meaningful numerator.
func workflowProgressNode(run *WorkflowRun, nodeID string) (index, total int, name string, ok bool) {
	if run == nil {
		return 0, 0, "", false
	}
	nodes := make([]WorkflowNode, 0, len(run.Graph.Nodes))
	for _, n := range run.Graph.Nodes {
		nodes = append(nodes, n)
		if n.Kind != NodeKindLoop {
			continue
		}
		if inner, err := workflowLoopGraph(n); err == nil {
			nodes = append(nodes, inner.Nodes...)
		}
	}
	for i, n := range nodes {
		if n.ID != nodeID {
			continue
		}
		name = strings.TrimSpace(n.Name)
		if name == "" {
			name = n.ID
		}
		return i + 1, len(nodes), name, true
	}
	return 0, 0, "", false
}

// resolveWorkflowVersion picks the immutable version a run snapshots.
func (s *ActivityService) resolveWorkflowVersion(ctx context.Context, userInput, choice string, versionID *string) (WorkflowVersion, error) {
	if s.workflows == nil {
		return WorkflowVersion{}, errors.New("workflow control-plane store unavailable")
	}
	if choice == CommentWorkflowChoiceSpecified {
		if versionID == nil || strings.TrimSpace(*versionID) == "" {
			return WorkflowVersion{}, errors.New("workflow_version_id required when workflow_choice=specified")
		}
		id := strings.TrimSpace(*versionID)
		// 选择器列的是 workflow（id+name），只传 workflow id 时解析到最新发布版本；
		// 传已发布的版本 id 则原样使用。
		if version, err := s.workflows.GetVersion(ctx, id); err == nil {
			return version, nil
		}
		if latest, ok := s.latestVersion(ctx, id); ok {
			return s.workflows.GetVersion(ctx, latest)
		}
		return WorkflowVersion{}, ErrVersionNotFound
	}
	// empty = let the recommender choose. A recommendation failure must not block
	// the message: fall back to the first available workflow with a live version.
	if s.recommender != nil {
		if rec, err := s.recommender.Recommend(ctx, userInput); err == nil && rec != nil {
			if id, ok := s.latestVersion(ctx, rec.WorkflowID); ok {
				return s.workflows.GetVersion(ctx, id)
			}
		}
	}
	id, ok := s.defaultWorkflowVersion(ctx)
	if !ok {
		return WorkflowVersion{}, ErrNoAvailableWorkflows
	}
	return s.workflows.GetVersion(ctx, id)
}

// latestVersion returns the highest published sequence for a workflow id.
func (s *ActivityService) latestVersion(ctx context.Context, workflowID string) (string, bool) {
	versions, err := s.workflows.ListVersions(ctx)
	if err != nil {
		return "", false
	}
	best, bestSeq := "", -1
	for _, v := range versions {
		if v.WorkflowID != workflowID {
			continue
		}
		seq := workflowVersionSeq(v.Version)
		if seq > bestSeq {
			best, bestSeq = v.Version, seq
		}
	}
	return best, best != ""
}

// defaultWorkflowVersion is the plan's getDefaultWorkflowID: the first
// auto-select eligible workflow that actually has a published version.
func (s *ActivityService) defaultWorkflowVersion(ctx context.Context) (string, bool) {
	available, err := s.workflows.ListAvailable(ctx)
	if err != nil {
		return "", false
	}
	for _, wf := range available {
		if wf == nil {
			continue
		}
		if id, ok := s.latestVersion(ctx, wf.ID); ok {
			return id, true
		}
	}
	return "", false
}

// workflowVersionSeq parses the ":vN" suffix produced by PublishDraft.
func workflowVersionSeq(version string) int {
	idx := strings.LastIndex(version, ":v")
	if idx < 0 {
		return 0
	}
	n, err := strconv.Atoi(version[idx+2:])
	if err != nil {
		return 0
	}
	return n
}

// OnWorkflowRunFailed moves the agent reply linked to runID to failed and keeps
// the error visible in the summary (Review Focus #3).
func (s *ActivityService) OnWorkflowRunFailed(ctx context.Context, runID, errMsg string) error {
	errMsg = strings.TrimSpace(errMsg)
	if errMsg == "" {
		errMsg = "unknown error"
	}
	return s.finishByRunID(ctx, runID, ActivityStatusFailed, errMsg)
}

// OnWorkflowRunCompleted moves the agent reply linked to runID to completed.
func (s *ActivityService) OnWorkflowRunCompleted(ctx context.Context, runID, summary string) error {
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
