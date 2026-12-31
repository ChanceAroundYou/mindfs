package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// 任务对话消息的统一入口（计划 2026-12-19 §7 / §16.4）。
//
// 用户留言的真值是 message_queue 里的一行：入队即持久，Router 忙时保留、
// 空闲时由 lane 调度；同一 client_message_id 幂等。消息被决策认领
// （InsertDecision）时删行完成所有权转移，原文进 Router Session 转录，
// 不再落 task_activities 占位行。
//
// 幂等键家族：
//   - clientmsg:<client_message_id> —— 调用方给了稳定 ID；
//   - taskmsg:<message id>          —— 每次投递一个新 ID。
// 旧运行时的 comment:<activity id> 键仍由 scheduleInstructions 的旧分支处理。

const (
	taskMessageKeyPrefixClient = "clientmsg:"
	taskMessageKeyPrefixFresh  = "taskmsg:"
)

// TaskMessage 是任务对话消息对外的稳定形态。字段集合即 REST/WS 契约：
// id/task_id/root_id/body/state/target_kind/created_at 必有，其余按现有
// 模型可选。
type TaskMessage struct {
	ProjectRouting    string                    `json:"project_routing,omitempty"`
	ID                string                    `json:"id"`
	TaskID            string                    `json:"task_id"`
	RootID            string                    `json:"root_id"`
	Body              string                    `json:"body"`
	State             string                    `json:"state"`
	TargetKind        string                    `json:"target_kind"`
	CreatedAt         time.Time                 `json:"created_at"`
	ClientMessageID   string                    `json:"client_message_id,omitempty"`
	WorkflowChoice    string                    `json:"workflow_choice,omitempty"`
	WorkflowVersionID string                    `json:"workflow_version_id,omitempty"`
	Agent             string                    `json:"agent,omitempty"`
	Model             string                    `json:"model,omitempty"`
	Effort            string                    `json:"effort,omitempty"`
	FastService       string                    `json:"fast_service,omitempty"`
	AgentMode         string                    `json:"agent_mode,omitempty"`
	Source            string                    `json:"source,omitempty"`
	Origin            string                    `json:"origin,omitempty"`
	Timeline          string                    `json:"timeline,omitempty"`
	ReplyID           string                    `json:"reply_id,omitempty"`
	ReplyToID         string                    `json:"reply_to_id,omitempty"`
	Attachments       []ProjectDialogAttachment `json:"attachments,omitempty"`
}

// taskMessagePayload 是随消息落库的选择元数据。它参与幂等载荷比较：
// 同一 client_message_id 重复投递时，元数据不同即冲突。
type taskMessagePayload struct {
	OrdinaryInitial         bool                      `json:"ordinary_initial,omitempty"`
	ProjectWorkflowSnapshot *WorkflowVersion          `json:"project_workflow_snapshot,omitempty"`
	ClientMessageID         string                    `json:"client_message_id,omitempty"`
	WorkflowChoice          string                    `json:"workflow_choice,omitempty"`
	WorkflowVersionID       string                    `json:"workflow_version_id,omitempty"`
	Agent                   string                    `json:"agent,omitempty"`
	Model                   string                    `json:"model,omitempty"`
	Effort                  string                    `json:"effort,omitempty"`
	FastService             string                    `json:"fast_service,omitempty"`
	AgentMode               string                    `json:"agent_mode,omitempty"`
	Source                  string                    `json:"source,omitempty"`
	Origin                  string                    `json:"origin,omitempty"`
	Timeline                string                    `json:"timeline,omitempty"`
	ReplyID                 string                    `json:"reply_id,omitempty"`
	ReplyToID               string                    `json:"reply_to_id,omitempty"`
	Attachments             []ProjectDialogAttachment `json:"attachments,omitempty"`
	// Deferred 标记「先不执行」：新建任务勾掉立即执行时首条留言带它入队，
	// 调度与恢复扫描都跳过，等 RunNow 清标后再派发（见 DispatchQueuedUserActivity）。
	Deferred       bool   `json:"deferred,omitempty"`
	WasDeferred    bool   `json:"was_deferred,omitempty"`
	RouterAnswerID string `json:"router_answer_id,omitempty"`
}

// TaskMessageInput 是任务消息入口的输入。Body 必填；ClientMessageID 提供
// 时作为幂等稳定 ID；workflow_choice 语义与旧留言入口一致。
type TaskMessageInput struct {
	RootID                  string
	TaskID                  string
	Body                    string
	ClientMessageID         string
	ProjectInitialMessageID string `json:"-"`
	WorkflowChoice          string
	WorkflowVersionID       *string
	ProjectWorkflowSnapshot *WorkflowVersion `json:"-"`
	Agent                   string
	Model                   string
	Effort                  string
	FastService             string
	AgentMode               string
	Source                  string
	Origin                  string
	Timeline                string
	ReplyID                 string
	ReplyToID               string
	Attachments             []ProjectDialogAttachment
	// Defer 置位时留言入队但不调度：任务停在「待开始」，等 RunNow 派发。
	Defer bool
	// 仅由已领取的 Router 提问卡填写，不信任外部 Source。
	routerAnswerID string
}

// PostTaskMessage 把一条用户留言持久进 message_queue 并交给 Router 调度。
// 返回值第二项 queued 表示「这次调用新入队了一条消息」：重复投递同一
// client_message_id 时返回已存在消息且 queued=false。Router 不可用时留言
// 仍保留在队列（queued=true），错误按 ErrRouterUnavailable 之外的调度失败
// 只记录日志、不影响入队结果。
func (s *ActivityService) PostTaskMessage(ctx context.Context, in TaskMessageInput) (TaskMessage, bool, error) {
	if s == nil || s.tasks == nil {
		return TaskMessage{}, false, errors.New("activity service requires a task store")
	}
	in, err := normalizeTaskMessageInput(in)
	if err != nil {
		return TaskMessage{}, false, err
	}
	task, err := s.tasks.GetTask(ctx, in.TaskID)
	if err != nil {
		return TaskMessage{}, false, err
	}
	if err := routeTaskStatusError(task.Status); err != nil {
		return TaskMessage{}, false, err
	}
	payload, err := json.Marshal(taskMessagePayload{
		ClientMessageID:         in.ClientMessageID,
		WorkflowChoice:          in.WorkflowChoice,
		WorkflowVersionID:       derefTaskMessageVersion(in.WorkflowVersionID),
		ProjectWorkflowSnapshot: in.ProjectWorkflowSnapshot,
		Agent:                   in.Agent,
		Model:                   in.Model,
		Effort:                  in.Effort,
		FastService:             in.FastService,
		AgentMode:               in.AgentMode,
		Source:                  in.Source,
		Origin:                  in.Origin,
		Timeline:                in.Timeline,
		ReplyID:                 in.ReplyID,
		ReplyToID:               in.ReplyToID,
		Attachments:             in.Attachments,
		Deferred:                in.Defer,
		RouterAnswerID:          in.routerAnswerID,
	})
	if err != nil {
		return TaskMessage{}, false, fmt.Errorf("marshal task message payload: %w", err)
	}
	msg := QueuedMessage{
		ID:          newID("msg"),
		RootID:      in.RootID,
		TaskID:      in.TaskID,
		TargetKind:  MessageTargetRouter,
		State:       MessageStateQueued,
		Body:        in.Body,
		PayloadJSON: string(payload),
	}
	if in.ProjectInitialMessageID != "" {
		msg.ID = in.ProjectInitialMessageID
	}
	if in.ClientMessageID != "" {
		msg.IdempotencyKey = taskMessageKeyPrefixClient + in.ClientMessageID
	} else {
		msg.IdempotencyKey = taskMessageKeyPrefixFresh + msg.ID
	}
	stored, created, err := s.tasks.MessageQueue().Enqueue(ctx, msg)
	if err != nil {
		return TaskMessage{}, false, err
	}
	if !created {
		// 同一稳定 ID 的重复投递：返回已存在的消息，不再入队。
		return taskMessageOf(stored), false, nil
	}
	message := taskMessageOf(stored)
	s.broadcastTaskMessageQueued(message)
	if in.Origin != "" && in.Origin != ProjectDialogOriginUser {
		if s.router != nil {
			if err := s.router.forwardOneProjectInstruction(ctx, s.tasks, stored); err != nil {
				logProjectInstructionHold(task.ID, err)
			}
		}
		return message, true, nil
	}
	if in.Defer {
		// 「先不执行」：留言留在队列等 RunNow 清标派发，不进 Router lane。
		return message, true, nil
	}
	if scheduleErr := s.scheduleTaskMessage(ctx, task, stored); scheduleErr != nil &&
		!errors.Is(scheduleErr, ErrRouterUnavailable) {
		// 入队已成功；调度失败只留日志，消息留在队列等恢复扫描重试。
		log.Printf("[task-message] schedule deferred task=%s message=%s err=%v", task.ID, stored.ID, scheduleErr)
	}
	return message, true, nil
}

// TaskMessages 列出任务的待消费对话留言。state 为空时返回全部未消费行。
func (s *ActivityService) TaskMessages(ctx context.Context, taskID, rootID, state string) ([]TaskMessage, error) {
	if s == nil || s.tasks == nil {
		return nil, errors.New("activity service requires a task store")
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, errors.New("task id required")
	}
	if _, err := s.tasks.GetTask(ctx, taskID); err != nil {
		return nil, err
	}
	rows, err := s.tasks.MessageQueue().ListConversationMessages(ctx, taskID, strings.TrimSpace(state))
	if err != nil {
		return nil, err
	}
	out := make([]TaskMessage, 0, len(rows))
	for _, row := range rows {
		if rootID != "" && row.RootID != strings.TrimSpace(rootID) {
			continue
		}
		out = append(out, taskMessageOf(row))
	}
	return out, nil
}

// CancelTaskMessage 取消一条未消费消息。消息已被消费或撤销时幂等返回
// (false, nil)。已被 lane 认领的消息删除后，回合消费前会跳过（见
// runRouterTurnLocked 的消息存在性检查）。
func (s *ActivityService) CancelTaskMessage(ctx context.Context, taskID, messageID, rootID string) (bool, error) {
	if s == nil || s.tasks == nil {
		return false, errors.New("activity service requires a task store")
	}
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return false, errors.New("message id required")
	}
	queue := s.tasks.MessageQueue()
	msg, err := queue.GetMessage(ctx, messageID)
	if err != nil {
		if errors.Is(err, ErrMessageNotFound) {
			return false, nil
		}
		return false, err
	}
	if msg.TaskID != strings.TrimSpace(taskID) {
		return false, fmt.Errorf("message %s belongs to task %s", messageID, msg.TaskID)
	}
	if rootID != "" && msg.RootID != strings.TrimSpace(rootID) {
		return false, fmt.Errorf("message %s belongs to root %s", messageID, msg.RootID)
	}
	deleted, err := queue.DiscardMessage(ctx, messageID)
	if err != nil {
		return false, err
	}
	if deleted {
		s.broadcastTaskMessageCancelled(taskMessageOf(msg))
	}
	return deleted, nil
}

// scheduleTaskMessage 把一条已入队的任务留言放进 Router lane（调用方不持锁）。
// 与旧路径的区别：不建占位行、不回读 task_activities，留言载荷随 trigger 走。
func (s *ActivityService) scheduleTaskMessage(ctx context.Context, task Task, msg QueuedMessage) error {
	if s.router == nil {
		return ErrRouterUnavailable
	}
	lane := s.router.lane(task.ID)
	lane.submit.Lock()
	defer lane.submit.Unlock()
	return s.scheduleTaskMessageLocked(ctx, task, msg)
}

// scheduleTaskMessageLocked 要求调用方已持 lane.submit 锁；scheduleInstructions
// 的整段循环也持这把锁，任务消息分支在内联调用它。
func (s *ActivityService) scheduleTaskMessageLocked(ctx context.Context, task Task, msg QueuedMessage, recoveredIDs ...string) error {
	rs := s.router
	if rs == nil || (rs.legacyModelForTest && rs.agent() == nil) {
		return ErrRouterUnavailable
	}
	mode := rs.service.RouterConfig().ModeForRoot(task.RootID)
	if rs.legacyModelForTest && mode != RouterModeRoute && mode != RouterModeCoordinate {
		return ErrRouterUnavailable
	}
	payload, err := decodeTaskMessagePayload(msg.PayloadJSON)
	if err != nil {
		return err
	}
	if payload.Deferred {
		// 「先不执行」的留言等 RunNow 清标（ClearMessageDeferred）后才调度；
		// 恢复扫描走到这里一律跳过，不然待开始任务会被 15s 扫描自动派发。
		return nil
	}
	RegisterRouterTurnMessageMeta(RouterTurnMessageMeta{
		MessageID: msg.ID, RootID: task.RootID, TaskID: task.ID,
		ContextKey: ProjectTaskContextKey(task.ID), TurnID: "msg:" + msg.ID,
		ReplyID: payload.ReplyID, ReplyToID: payload.ReplyToID,
		Source: payload.Source, Origin: payload.Origin, Timeline: payload.Timeline,
		RawBody: msg.Body, Attachments: payload.Attachments,
	})
	if s.tasks != nil {
		RecordRouterPendingInputForTask(ctx, s.tasks.db, task.RootID, task.ID, msg.ID, payload.Source, msg.Body)
	}
	um := RouterUserMessage{
		recoveredIDs:      recoveredIDs,
		ID:                msg.ID,
		Body:              msg.Body,
		WorkflowChoice:    payload.WorkflowChoice,
		WorkflowVersionID: payload.WorkflowVersionID,
		At:                msg.CreatedAt,
	}
	trigger := RouterTrigger{
		Kind:        RouterTriggerUserMessage,
		TaskID:      task.ID,
		RootID:      task.RootID,
		UserMessage: &um,
		TriggerRef:  msg.ID,
		TurnID:      "msg:" + msg.ID,
		Mode:        mode,
		Agent:       payload.Agent,
		Model:       payload.Model,
		Effort:      payload.Effort,
	}
	if err := s.prepareLegacyTaskMessageTurn(ctx, task); err != nil {
		// 协调模式下，提问卡答复属于当前 Run。并行节点仍在执行时也应
		// 交给原 Router 判断，不取代 Run，普通留言仍走原来的排队规则。
		if !errors.Is(err, ErrWorkflowTurnActive) || mode != RouterModeCoordinate ||
			payload.RouterAnswerID == "" || payload.ClientMessageID != "answer:"+payload.RouterAnswerID ||
			len(recoveredIDs) != 0 {
			return err
		}
	}
	// Enqueue 内部按 TurnID 去重（active/queued 都不重复排入）。
	rs.enqueueInstruction(ctx, trigger)
	return nil
}

func (s *ActivityService) prepareLegacyTaskMessageTurn(ctx context.Context, task Task) error {
	if s.router != nil && !s.router.legacyModelForTest {
		return nil
	}
	return s.prepareTaskMessageTurn(ctx, task)
}

// prepareTaskMessageTurn 跑与旧路径相同的回合前置守卫，只是没有占位行可标
// 失败：守卫拒绝时留言留在队列，等任务状态变化后由恢复扫描重试。
func (s *ActivityService) prepareTaskMessageTurn(ctx context.Context, task Task) error {
	if s.lifecycle == nil {
		return nil
	}
	if err := s.lifecycle.PrepareNewUserTurn(ctx, task, false); err != nil {
		return err
	}
	return nil
}

// messageAnchorActivity 把一条消息载荷变成回合内可见的「用户留言锚点」。
// 它只在内存里存在、不落 task_activities：reply_to_id、workflow choice、
// 终态闸门都从这个锚点读，消息 ID 就是稳定关联 ID。
func messageAnchorActivity(um *RouterUserMessage, task Task) *TaskActivity {
	if um == nil {
		return nil
	}
	return &TaskActivity{
		ID:                um.ID,
		RootID:            task.RootID,
		TaskID:            task.ID,
		Type:              ActivityTypeUserMessage,
		Role:              RoleUser,
		Body:              um.Body,
		WorkflowChoice:    um.WorkflowChoice,
		WorkflowVersionID: um.WorkflowVersionID,
		CreatedAt:         um.At,
	}
}

func normalizeTaskMessageInput(in TaskMessageInput) (TaskMessageInput, error) {
	// 原文必须按用户发送的样子保存（包括首尾空白/换行）；去空白只用于校验非空。
	if strings.TrimSpace(in.Body) == "" {
		return in, ErrEmptyActivityBody
	}
	in.TaskID = strings.TrimSpace(in.TaskID)
	if in.TaskID == "" {
		return in, errors.New("task id required")
	}
	in.ClientMessageID = strings.TrimSpace(in.ClientMessageID)
	choice, err := normalizeWorkflowChoice(in.WorkflowChoice)
	if err != nil {
		return in, err
	}
	in.WorkflowChoice = choice
	if choice == CommentWorkflowChoiceSpecified {
		version := strings.TrimSpace(derefTaskMessageVersion(in.WorkflowVersionID))
		if version == "" {
			return in, errors.New("workflow_version_id required when workflow_choice=specified")
		}
		in.WorkflowVersionID = &version
	}
	in.Agent = strings.TrimSpace(in.Agent)
	in.Model = strings.TrimSpace(in.Model)
	in.Effort = strings.TrimSpace(in.Effort)
	in.FastService = strings.TrimSpace(in.FastService)
	in.AgentMode = strings.TrimSpace(in.AgentMode)
	in.Source = strings.TrimSpace(in.Source)
	in.Origin = strings.TrimSpace(in.Origin)
	in.Timeline = strings.TrimSpace(in.Timeline)
	in.ReplyID = strings.TrimSpace(in.ReplyID)
	in.ReplyToID = strings.TrimSpace(in.ReplyToID)
	in.Attachments = normalizeProjectDialogAttachments(in.Attachments)
	return in, nil
}

func derefTaskMessageVersion(v *string) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(*v)
}

func taskMessageOf(msg QueuedMessage) TaskMessage {
	payload, _ := decodeTaskMessagePayload(msg.PayloadJSON)
	return TaskMessage{
		ID:                msg.ID,
		TaskID:            msg.TaskID,
		RootID:            msg.RootID,
		Body:              msg.Body,
		State:             string(msg.State),
		TargetKind:        msg.TargetKind,
		CreatedAt:         msg.CreatedAt,
		ClientMessageID:   payload.ClientMessageID,
		WorkflowChoice:    payload.WorkflowChoice,
		WorkflowVersionID: payload.WorkflowVersionID,
		Agent:             payload.Agent,
		Model:             payload.Model,
		Effort:            payload.Effort,
		FastService:       payload.FastService,
		AgentMode:         payload.AgentMode,
		Source:            payload.Source,
		Origin:            payload.Origin,
		Timeline:          payload.Timeline,
		ReplyID:           payload.ReplyID,
		ReplyToID:         payload.ReplyToID,
		Attachments:       payload.Attachments,
	}
}

func decodeTaskMessagePayload(raw string) (taskMessagePayload, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return taskMessagePayload{}, nil
	}
	var payload taskMessagePayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return taskMessagePayload{}, fmt.Errorf("decode task message payload: %w", err)
	}
	return payload, nil
}

// isTaskMessageKey 判断幂等键是否属于任务消息家族（新运行时）。
func isTaskMessageKey(key string) bool {
	if _, ok := strings.CutPrefix(key, taskMessageKeyPrefixFresh); ok {
		return true
	}
	_, ok := strings.CutPrefix(key, taskMessageKeyPrefixClient)
	return ok
}

func (s *ActivityService) broadcastTaskMessageQueued(message TaskMessage) {
	if s == nil || s.taskMessageBroadcaster == nil {
		return
	}
	s.taskMessageBroadcaster.TaskMessageQueued(message)
}

func (s *ActivityService) broadcastTaskMessageCancelled(message TaskMessage) {
	if s == nil || s.taskMessageBroadcaster == nil {
		return
	}
	s.taskMessageBroadcaster.TaskMessageCancelled(message)
}
