package kanban

import (
	"context"
	"errors"
	"strings"
	"time"
)

// 任务级动作：暂停 / 恢复 / 完成 / 取消 / 失败 / 删除。
//
// 普通首发在执行层启动，已有 Run 沿用驱动器。

func (s *Service) Pause(ctx context.Context, in MoveInput) (TaskDetail, error) {
	store, task, err := s.loadForMove(ctx, in.RootID, in.TaskID)
	if err != nil {
		return TaskDetail{}, err
	}
	if isTerminalStatus(task.Status) {
		return store.GetDetail(ctx, task.ID)
	}
	if _, wf, werr := s.runflowForTask(ctx, store, task.ID); werr != nil {
		return TaskDetail{}, werr
	} else if wf {
		if err := s.PauseRunflow(ctx, in.RootID, task.ID, in.Reason); err != nil {
			return TaskDetail{}, err
		}
		return store.GetDetail(ctx, task.ID)
	}
	// 直连任务：先打断当前回合（执行层），再把任务头落回 pending（paused 已退休，
	// started_at 保留，UI 显示「待处理」）。TerminateDirectTurn 只处理回合与回复行，
	// 任务头由这里写；停止现场由 task_paused 事件承载。
	if activitySvc, svcErr := s.ActivityServiceForRoot(task.RootID); svcErr == nil {
		activitySvc.TerminateDirectTurn(ctx, task, in.Reason)
	}
	return s.setTaskStatus(ctx, in.RootID, in.TaskID, StatusPending, "task_paused", in.Reason, false)
}

func (s *Service) Resume(ctx context.Context, in MoveInput) (TaskDetail, error) {
	transitionCtx := ctx
	ctx = withoutProjectTransition(ctx)
	store, task, err := s.loadForMove(ctx, in.RootID, in.TaskID)
	if err != nil {
		return TaskDetail{}, err
	}
	if task.Status != StatusPending {
		if _, ok := transitionCtx.Value(projectTransitionKey{}).(projectTransition); ok {
			return TaskDetail{}, ErrProjectActionSubmitUnknown
		}
		// running 幂等返回；终态任务不唤醒——重开与重试走 Reopen / RetryWorkflowTask。
		return store.GetDetail(ctx, task.ID)
	}
	run, wf, err := s.runflowForTask(ctx, store, task.ID)
	if err != nil {
		return TaskDetail{}, err
	}
	if err := validateProjectTransitionBinding(transitionCtx, task, run); err != nil {
		return TaskDetail{}, err
	}
	if err := rejectActiveTerminalScope(ctx, store, task.ID); err != nil {
		return TaskDetail{}, err
	}
	if err := resumeMigratedProjectPause(ctx, store, task); err != nil {
		return TaskDetail{}, err
	}
	if wf {
		// 停摆时本轮 open 行被取消/打断；恢复先为这些行重开 attempt，再唤醒同一个
		// run。等用户答复/审批的 parked 行不在重开之列，留给用户收口。
		if err := s.retryPausedWorkflowNodes(ctx, store, in.RootID, task.ID, in.Reason, run, transitionCtx); err != nil {
			return TaskDetail{}, err
		}
		if err := s.ResumeRunflow(transitionCtx, in.RootID, task.ID, in.Reason); err != nil {
			return TaskDetail{}, err
		}
		return store.GetDetail(ctx, task.ID)
	}
	if handled, err := s.startOrdinaryTask(ctx, in.RootID, task.ID, true); handled {
		if err != nil {
			detail, _ := store.GetDetail(ctx, task.ID)
			return detail, err
		}
		return store.GetDetail(ctx, task.ID)
	} else if err != nil {
		return TaskDetail{}, err
	}
	if _, err := s.setTaskStatus(transitionCtx, in.RootID, in.TaskID, StatusRunning, "resumed", in.Reason, false); err != nil {
		return TaskDetail{}, err
	}
	// 旧任务沿用原队列恢复路径。
	if activitySvc, svcErr := s.ActivityServiceForRoot(task.RootID); svcErr == nil {
		if _, _, err := activitySvc.DispatchQueuedUserActivity(ctx, task.ID); err != nil && !errors.Is(err, ErrRouterUnavailable) {
			return TaskDetail{}, err
		}
	}
	return store.GetDetail(ctx, task.ID)
}

// RunNow：唤醒当前 driver 或派发排队留言；纯对话任务的回合由用户留言驱动，
// 按钮本身不另起一轮。要重启被停摆打断的一轮走 Resume（它会为重开行补 attempt）。
//
// 例外是「新建任务时勾掉了立即执行」：首条留言以 queued 落库、一直没人派发。
// 普通任务按首发快照启动，旧任务只派发最早一条。
func (s *Service) RunNow(ctx context.Context, in MoveInput) (TaskDetail, error) {
	store, task, err := s.loadForMove(ctx, in.RootID, in.TaskID)
	if err != nil {
		return TaskDetail{}, err
	}
	if isTerminalStatus(task.Status) {
		return store.GetDetail(ctx, task.ID)
	}
	if err := rejectActiveTerminalScope(ctx, store, task.ID); err != nil {
		return TaskDetail{}, err
	}
	if err := resumeMigratedProjectPause(ctx, store, task); err != nil {
		return TaskDetail{}, err
	}
	if _, wf, werr := s.runflowForTask(ctx, store, task.ID); werr != nil {
		return TaskDetail{}, werr
	} else if wf {
		if err := s.WakeRunflow(ctx, in.RootID, task.ID, "run_now"); err != nil {
			return TaskDetail{}, err
		}
		return store.GetDetail(ctx, task.ID)
	}
	if handled, err := s.StartOrdinaryTask(ctx, in.RootID, task.ID); handled {
		if err != nil {
			detail, _ := store.GetDetail(ctx, task.ID)
			return detail, err
		}
		return store.GetDetail(ctx, task.ID)
	} else if err != nil {
		return TaskDetail{}, err
	}
	if activitySvc, svcErr := s.ActivityServiceForRoot(task.RootID); svcErr == nil {
		if _, _, err := activitySvc.DispatchQueuedUserActivity(ctx, task.ID); err != nil && !errors.Is(err, ErrRouterUnavailable) {
			return TaskDetail{}, err
		}
	}
	return store.GetDetail(ctx, task.ID)
}

func (s *Service) Fail(ctx context.Context, in MoveInput) (TaskDetail, error) {
	store, task, err := s.loadForMove(ctx, in.RootID, in.TaskID)
	if err != nil {
		return TaskDetail{}, err
	}
	if isTerminalStatus(task.Status) {
		return store.GetDetail(ctx, task.ID)
	}
	if _, wf, werr := s.runflowForTask(ctx, store, task.ID); werr != nil {
		return TaskDetail{}, werr
	} else if wf {
		// fail 已退休：任务头落 cancelled（理由保留），Run 事件仍是 RunFailed，
		// Router 照旧收到「这一轮失败」的通知。
		return s.finishRunflowByOperator(ctx, in.RootID, task.ID, StatusCancelled, "task_failed", WorkflowEventRunFailed, in.Reason)
	}
	return s.setTaskStatus(ctx, in.RootID, in.TaskID, StatusCancelled, "task_failed", in.Reason, true)
}

func (s *Service) Cancel(ctx context.Context, in MoveInput) (TaskDetail, error) {
	store, task, err := s.loadForMove(ctx, in.RootID, in.TaskID)
	if err != nil {
		return TaskDetail{}, err
	}
	if isTerminalStatus(task.Status) {
		return store.GetDetail(ctx, task.ID)
	}
	if _, wf, werr := s.runflowForTask(ctx, store, task.ID); werr != nil {
		return TaskDetail{}, werr
	} else if wf {
		if err := s.CancelRunflow(ctx, in.RootID, task.ID, in.Reason); err != nil {
			return TaskDetail{}, err
		}
		return store.GetDetail(ctx, task.ID)
	}
	return s.setTaskStatus(ctx, in.RootID, in.TaskID, StatusCancelled, "cancelled", in.Reason, true)
}

// Reopen：把终态任务（完成 / 失败 / 取消）放回「待审核」，让这条对话继续。
//
// 终态是封板，封错了得有出路：用户点「完成」点早了、任务被一次偶发失败带进
// 已结束、取消之后又改主意，以前只能删卡重建（2026-11-19 用户要求补这个按钮）。
//
// 只改任务行：上一轮的 Run、回复与结果摘要是证据，原样保留。下一轮留言由
// PrepareNewUserTurn 按「终态 Run 不算取代」的语义新开一条，不会改写旧结论。
// 非终态任务是幂等的（返回当前详情、不写事件、不广播）。
func (s *Service) Reopen(ctx context.Context, in MoveInput) (TaskDetail, error) {
	store, task, err := s.loadForMove(ctx, in.RootID, in.TaskID)
	if err != nil {
		return TaskDetail{}, err
	}
	if !isTerminalStatus(task.Status) {
		return store.GetDetail(ctx, task.ID)
	}
	previous := task.Status
	if err := store.ReopenTask(ctx, task.ID); err != nil {
		return TaskDetail{}, err
	}
	if _, err := NewPendingAskStore(store.db).EndOpenWorkflowQuestionAsksForTask(ctx, task.ID, "task reopened"); err != nil {
		return TaskDetail{}, err
	}
	_ = store.AddEvent(ctx, TaskEvent{
		ID:        newID("event"),
		TaskID:    task.ID,
		Type:      "reopened",
		Payload:   eventPayload(map[string]any{"from": previous, "reason": strings.TrimSpace(in.Reason)}),
		CreatedAt: time.Now().UTC(),
	})
	detail, err := store.GetDetail(ctx, task.ID)
	if err == nil && s.Runner != nil {
		s.Runner.TaskUpdated(in.RootID, detail)
	}
	return detail, err
}

// Complete：任何非终态任务都可一键完成。
// 不看会话/worktree 是否还在——会话被删、worktree 丢了，任务状态照样能人工收尾，
// 否则这些任务会永远卡在 running 没法推进。
func (s *Service) Complete(ctx context.Context, in MoveInput) (TaskDetail, error) {
	store, task, err := s.loadForMove(ctx, in.RootID, in.TaskID)
	if err != nil {
		return TaskDetail{}, err
	}
	if isTerminalStatus(task.Status) {
		return store.GetDetail(ctx, task.ID)
	}
	if _, wf, werr := s.runflowForTask(ctx, store, task.ID); werr != nil {
		return TaskDetail{}, werr
	} else if wf {
		// D7: Complete is a human assertion, not a node result. It freezes open
		// work like cancel but persists success and records run_completed.
		return s.finishRunflowByOperator(ctx, in.RootID, task.ID, StatusSuccess, "completed", WorkflowEventRunCompleted, in.Reason)
	}
	return s.setTaskStatus(ctx, in.RootID, in.TaskID, StatusSuccess, "completed", in.Reason, true)
}

func (s *Service) Status(ctx context.Context, rootID, taskID string) (TaskDetail, error) {
	return s.GetTask(ctx, rootID, taskID)
}

// DeleteTask 删掉一张任务卡 —— 只有卡片，worktree / 分支 / 会话一律不碰。
//
// 为什么要有它：看板上的卡只会累积。终态任务留着是为了看历史，看完得能清掉，
// 而「取消」只把状态改成 cancelled，卡片照旧留在板上。
//
// **只在任务没在跑时允许**：agent 还活着时删卡，随后的写入会落空（UPDATE 打到
// 不存在的行上），或者把卡又插回来 —— 与「删掉」相反。判据复用收尾那条
// assertNotRunning（会话在不在回复是金标准，见 worktree_finish.go）。
func (s *Service) DeleteTask(ctx context.Context, in MoveInput) error {
	store, task, err := s.loadForMove(ctx, in.RootID, in.TaskID)
	if err != nil {
		return err
	}
	if err := s.assertNotRunning(ctx, store, task); err != nil {
		return err
	}
	// 先关进程内 lane 再删库：卡片消失之后不能还有回合在跑，也不能留一堆
	// 排队回合去拿一张已不存在的任务调模型。lane 是每任务一条，关它不影响
	// 同 root 的其他任务。
	s.CloseRouterTask(ctx, in.RootID, task.ID)
	return store.DeleteTask(ctx, task.ID)
}
