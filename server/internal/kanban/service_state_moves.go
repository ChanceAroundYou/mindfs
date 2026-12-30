package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

// UpdateTaskLastError 写任务的唯一错误字段并广播 task.updated（G-WTQ：原
// UpdateTaskAuxFlags 的 SessionError 通道折叠进 last_error）。空串 = 清除。
// 提问徽标不再经此路：ask 状态的真值源是 pending_asks，事件层不再写 aux 旗。
func (s *Service) UpdateTaskLastError(ctx context.Context, rootID, taskID, lastError string) (TaskDetail, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return TaskDetail{}, err
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return TaskDetail{}, err
	}
	if err := store.UpdateTaskLastError(ctx, task.ID, lastError); err != nil {
		return TaskDetail{}, err
	}
	detail, err := store.GetDetail(ctx, task.ID)
	if err == nil && s.Runner != nil {
		s.Runner.TaskUpdated(rootID, detail)
	}
	return detail, err
}

// NotifyTaskCardChanged 触发一次 task.updated，让看板重拉这张卡。
//
// 提问卡不写任务行时也需要它：router ask 生命周期只广播活动事件，而看板只认
// task.updated —— 卡上的「等你回答」徽标因此要等下一次别的事件才出现/消失。
// 读取失败不报错：下一次整包刷新会兜底。
func (s *Service) NotifyTaskCardChanged(ctx context.Context, rootID, taskID string) {
	if s == nil {
		return
	}
	rootID = strings.TrimSpace(rootID)
	taskID = strings.TrimSpace(taskID)
	if rootID == "" || taskID == "" {
		return
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return
	}
	// 调用点常在回合收尾路径上，上一层的 ctx 可能已经取消；通知本身很短，
	// 用脱离取消的 ctx + 超时，避免「卡已经落库、看板却没收到」。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	detail, err := store.GetDetail(ctx, taskID)
	if err != nil || s.Runner == nil {
		return
	}
	s.Runner.TaskUpdated(rootID, detail)
}

// setTaskStatus 改任务状态（Pause/Resume/Cancel/Fail 共用）。
// 终态任务不再接受任何状态改写：已归档的任务不能被 Resume/Pause 复活。
func (s *Service) setTaskStatus(ctx context.Context, rootID, taskID, status, eventType, reason string, terminal bool) (TaskDetail, error) {
	return s.setTaskStatusWithSeal(ctx, rootID, taskID, status, eventType, reason, terminal, nil)
}

// setTaskStatusWithSeal 允许调用方复用已经完成的终态封板与撤权结果，避免
// 同一次取消在写终态时重复调用 Worker/外部作业撤权端口。
func (s *Service) setTaskStatusWithSeal(ctx context.Context, rootID, taskID, status, eventType, reason string, terminal bool, preSealed *StopScopeResult) (TaskDetail, error) {
	transition, hasTransition := ctx.Value(projectTransitionKey{}).(projectTransition)
	if hasTransition && transition.event != eventType {
		return TaskDetail{}, ErrProjectActionSubmitConflict
	}
	if hasTransition {
		ctx = withoutProjectTransition(ctx)
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return TaskDetail{}, err
	}
	existingSummary := ""
	var currentTask Task
	if current, getErr := store.GetTask(ctx, taskID); getErr == nil {
		currentTask = current
		existingSummary = strings.TrimSpace(current.ResultSummary)
		if isTerminalStatus(current.Status) {
			if hasTransition {
				return TaskDetail{}, ErrProjectActionSubmitUnknown
			}
			// 状态没变（已经是终态了），刻意不播：推一条与现状相同的 task.updated
			// 只会让每个客户端白做一次重渲染。
			return store.GetDetail(ctx, current.ID)
		}
	}
	// 先写摘要、再落终态：终态一旦提交，重试会在上面的守卫处直接返回，
	// 摘要或事件永远补不上。摘要失败时任务必须仍是可重试的非终态。
	var sealRes *StopScopeResult
	if terminal {
		// 终态必须覆盖上一轮留下的「等你决定」摘要：卡片最显眼的位置不能
		// 继续描述一个已经不存在的下一步。
		if summary := terminalResultSummary(status, reason, existingSummary); summary != "" {
			if err := store.UpdateTaskResultSummary(ctx, taskID, summary); err != nil {
				return TaskDetail{}, err
			}
		}
		// 先封终态调度闸并撤权，再写任务终态，避免窗口内旧身份继续领取/投递/写入。
		if preSealed != nil {
			copyRes := *preSealed
			sealRes = &copyRes
		} else {
			_, res, err := s.sealAndRevokeTerminal(ctx, store, currentTask, status, strings.TrimSpace(reason))
			if err != nil {
				return TaskDetail{}, err
			}
			sealRes = &res
		}
	} else if status == StatusRunning {
		if err := s.reauthorizeNonTerminalStopScopes(ctx, store, taskID); err != nil {
			return TaskDetail{}, err
		}
	} else if err := s.sealStopRunIfNeeded(ctx, store, currentTask, reason, eventType); err != nil {
		return TaskDetail{}, err
	}
	event := TaskEvent{
		ID: newID("event"), TaskID: strings.TrimSpace(taskID), Type: eventType,
		Payload: eventPayload(map[string]any{"reason": strings.TrimSpace(reason)}), CreatedAt: time.Now().UTC(),
	}
	if hasTransition {
		if err := recordProjectTransition(ctx, store, strings.TrimSpace(taskID), status, event, transition); err != nil {
			return TaskDetail{}, err
		}
	} else {
		if err := store.UpdateTaskStatus(ctx, taskID, status, terminal); err != nil {
			return TaskDetail{}, err
		}
	}
	var confirmErr error
	if sealRes != nil {
		confirmErr = s.confirmStopScopeResult(ctx, store, *sealRes)
	}
	if !hasTransition {
		_ = store.AddEvent(ctx, event)
	}

	detail, err := store.GetDetail(ctx, taskID)
	// Pause/Resume/Cancel/Fail 的界面反馈全靠这条推送。以前不发、只由 HTTP handler
	// 补，于是任何非 HTTP 调用方推不出去，别的客户端看到的还是暂停前的状态。
	if err == nil && s.Runner != nil {
		s.Runner.TaskUpdated(rootID, detail)
	}
	// 终态是「人不在电脑前也需要知道」的那一类消息；waiting_user 是正常轮次，
	// 每轮都推等于每轮都吵人。已经在终态的任务在上面的守卫处就返回了，
	// 所以这里每个任务每个终态只推一次。
	if terminal && err == nil {
		s.notifyCard(ctx, CardNotice{
			ID:        "notice-" + detail.Task.ID + "-" + status + "-" + strconv.FormatInt(time.Now().UnixNano(), 10),
			Kind:      CardKindNotice,
			RootID:    detail.Task.RootID,
			TaskID:    detail.Task.ID,
			TaskTitle: taskTitle(detail.Task), TaskNumber: detail.Task.TaskNumber,
			Status: status, Summary: strings.TrimSpace(reason),
		})
		s.maybeAutoFinishWorktree(ctx, rootID, taskID)
	}
	if err == nil {
		err = confirmErr
	}
	return detail, err
}

// terminalResultSummary 给终态一个可读结论：操作员给了原因就用原因；
// 完成是操作员对结果的断言，已写好的摘要比通用文案有信息量，保留；
// 失败/取消则是打断，旧回合的「等你决定」摘要必须换成终态。
func terminalResultSummary(status, reason, existing string) string {
	if trimmed := strings.TrimSpace(reason); trimmed != "" {
		return trimmed
	}
	if status == StatusSuccess && existing != "" {
		return existing
	}
	switch status {
	case StatusSuccess:
		return "任务已完成"
	case StatusCancelled:
		return "任务已取消"
	default:
		return ""
	}
}

// recordTaskError 把一条错误写到任务的 last_error 上并广播（G-WTQ：原 aux_flags.session_error 通道）。
func (s *Service) recordTaskError(ctx context.Context, store *TaskStore, task Task, message string) error {
	message = strings.TrimSpace(message)
	if message == "" {
		return nil
	}
	current, err := store.GetTask(ctx, task.ID)
	if err != nil {
		return err
	}
	current.LastError = message
	current.UpdatedAt = time.Now().UTC()
	if err := store.UpdateTask(ctx, current); err != nil {
		return err
	}
	_ = store.AddEvent(ctx, TaskEvent{
		ID:        newID("event"),
		TaskID:    current.ID,
		Type:      "task_error",
		Payload:   eventPayload(map[string]any{"message": message}),
		CreatedAt: time.Now().UTC(),
	})
	if detail, err := store.GetDetail(ctx, current.ID); err == nil && s.Runner != nil {
		s.Runner.TaskUpdated(current.RootID, detail)
	}
	return nil
}

func (s *Service) loadForMove(ctx context.Context, rootID, taskID string) (*TaskStore, Task, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return nil, Task{}, err
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return nil, Task{}, err
	}
	return store, task, nil
}

func (s *Service) taskStore(rootID string) (*TaskStore, error) {
	rootID = strings.TrimSpace(rootID)
	if rootID == "" {
		return nil, errors.New("root_id required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stores == nil {
		s.stores = map[string]*TaskStore{}
	}
	if store := s.stores[rootID]; store != nil {
		return store, nil
	}
	if s.Roots == nil {
		return nil, errors.New("root provider not configured")
	}
	root, err := s.Roots.GetRoot(rootID)
	if err != nil {
		return nil, err
	}
	store, err := NewTaskStore(root)
	if err != nil {
		return nil, err
	}
	store.onExecRelease = func(ctx context.Context, rootID, taskID string) {
		s.projectExecAfterRelease(ctx, rootID, taskID)
	}
	s.stores[rootID] = store
	return store, nil
}

// projectExecAfterRelease 是并发闸的释放侧：任务离开 running 后事件驱动地
// 补位排队，不轮询、不抢占。失败只记日志，不回写状态写入本身。
func (s *Service) projectExecAfterRelease(ctx context.Context, rootID, taskID string) {
	store, err := s.taskStore(rootID)
	if err != nil {
		kanbanLogDebugf("[project-exec] release lookup %s: %v", rootID, err)
		return
	}
	if err := s.projectExecQueueTick(ctx, store, time.Now().UTC()); err != nil {
		kanbanLogDebugf("[project-exec] release tick %s: %v", taskID, err)
	}
}

func eventPayload(value map[string]any) string {
	payload, err := json.Marshal(value)
	if err != nil {
		return "{}"
	}
	return string(payload)
}

// RenderPrompt 替换提示词里的 {key} 占位符。空值刻意保留原样还是抹成空串？
// 这里按「有值才替换」处理：调用方只传真正有值的键，缺键说明这一段没有那个
// 上下文，留在原文里更容易被发现（与 workflow 节点解析的历史行为一致）。
func RenderPrompt(template string, values map[string]string) string {
	out := template
	for key, value := range values {
		out = strings.ReplaceAll(out, "{"+key+"}", value)
	}
	return out
}
