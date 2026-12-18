package kanban

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"
)

// 收尾结果与「卡住后自动续跑」。
//
// 收尾是两段：agent 回合（commit / merge）与机械清场（合并 → 拆目录 → 删分支 → 搬会话）。
// 任务卡上的「收尾完成」必须等两段都成功才能写。以前回合结束就无条件写 finish_finished，
// 清场在后面异步失败时只剩一行日志与一条 WS toast —— 用户看到「已完成」，目录却还在，
// 唯一的现象就是下一次点收尾又从头来一遍。

// finishRetryLimit 是连续清场失败后自动续跑的上限。
//
// 失败原因通常是仓库状态（冲突、残留改动），用户下一轮对话可能已经解决，所以值得
// 自动再试；但如果是二进制/环境层面的稳定故障，每轮都重试只会反复打扰。超过上限后
// 停在 waiting_user，保留手工「收尾」按钮作为逃生口。
const finishRetryLimit = 2

// RecordFinishOutcome 记录一次完整收尾流程的最终结果（回合 + 清场都算完）。
//
// 只由回合路径调用：begin-finish 的同步清场失败会回落到 agent 回合，那不是最终结果；
// 直接 finish-worktree 接口的失败已经由 HTTP 409 表达，也不该改任务状态。
func (s *Service) RecordFinishOutcome(ctx context.Context, rootID, taskID string, succeeded bool, message string) {
	if s == nil {
		return
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return
	}
	if succeeded {
		if !isTerminalStatus(task.Status) {
			_, _ = s.setTaskStatus(ctx, rootID, taskID, StatusWaitingUser, "finish_finished", "", false)
			return
		}
		// 终态任务（自动收尾的 plan.Merged 路径）不改状态，但仍要留成功事件：
		// 它是 finish_pending 的结算点，没有它，下一次回合结算会把旧失败当成还没处理。
		_ = store.AddEvent(ctx, TaskEvent{
			ID: newID("event"), TaskID: taskID, Type: "finish_finished",
			Payload:   eventPayload(map[string]any{}),
			CreatedAt: time.Now().UTC(),
		})
		return
	}
	msg := strings.TrimSpace(message)
	if msg == "" {
		msg = "收尾清场失败"
	}
	if !isTerminalStatus(task.Status) {
		_, _ = s.setTaskStatus(ctx, rootID, taskID, StatusWaitingUser, "finish_teardown_failed", msg, false)
	} else {
		_ = store.AddEvent(ctx, TaskEvent{
			ID: newID("event"), TaskID: taskID, Type: "finish_teardown_failed",
			Payload:   eventPayload(map[string]any{"message": msg}),
			CreatedAt: time.Now().UTC(),
		})
	}
	_ = s.recordTaskError(ctx, store, task, msg)
	// 解掉 finish_auto_queued 占坑：一次暂时性失败不该永久挡住后续终态重试。
	s.recordAutoFinishFailureEvent(ctx, rootID, taskID, "收尾失败："+msg)
}

// ResumeBlockedWorktreeFinish 在一次会话回合结算后，检查是否有被卡住的收尾并补做。
//
// 收尾回合撞上冲突时，提示词要求 agent 停下来问人并**不输出**完成标记，那一轮按失败
// 处理，收尾停在「合并未完成」。用户解决冲突后，不该还得记得再点一次收尾：下一轮
// 对话结算时如果仓库已经能机械收尾，就直接把机械部分补完。
//
// 判据全部来自持久化事件与仓库现状，不靠「刚才那轮是不是用户消息」：
//   - 最近一次收尾事件是 failure（finish_turn_failed / finish_teardown_failed）；
//   - 连续清场失败没超过 finishRetryLimit；
//   - PlanFinishWorktree 现在判定为机械可做。
func (s *Service) ResumeBlockedWorktreeFinish(rootID, sessionKey string) {
	if s == nil {
		return
	}
	rootID = strings.TrimSpace(rootID)
	sessionKey = strings.TrimSpace(sessionKey)
	if rootID == "" || sessionKey == "" {
		return
	}
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				log.Printf("[kanban/finish] resume panic root=%s session=%s: %v", rootID, sessionKey, recovered)
			}
		}()
		ctx := context.Background()
		store, err := s.taskStore(rootID)
		if err != nil {
			return
		}
		// 收尾续跑要连 Router 会话一起认：主会话被删、执行侧绑定清空之后，任务只剩
		// Router 会话这一条链接，用窄反查会直接 return，被挡住的收尾永远续不上。
		taskID, err := store.TaskIDForSessionOrRouter(ctx, sessionKey)
		if err != nil || strings.TrimSpace(taskID) == "" {
			return
		}
		task, err := store.GetTask(ctx, taskID)
		if err != nil || !task.CreateWorktree || strings.TrimSpace(task.ArchivedAt) != "" {
			return
		}
		if s.Finishing(rootID, taskID) || s.TaskBusy(ctx, rootID, taskID) {
			return
		}
		pending, err := s.finishPending(ctx, store, taskID)
		if err != nil || !pending {
			return
		}
		// 目录已经拆过（重复收尾）：没有可清场的活，把 pending 结算成成功即可。
		// 不能往下走 FinishTaskWorktree —— 它对空路径是严格报错的（守住
		// 「先清归属再拆目录」的顺序不变量），那会把一次幂等收尾写成失败。
		if strings.TrimSpace(task.WorktreePath) == "" {
			s.RecordFinishOutcome(ctx, rootID, taskID, true, "")
			return
		}
		plan, err := s.PlanFinishWorktree(ctx, rootID, taskID)
		if err != nil || !plan.Mechanical {
			return
		}
		_, finishErr := s.FinishTaskWorktree(ctx, FinishWorktreeInput{
			RootID: rootID, TaskID: taskID, DeleteBranch: true, PruneOrphans: true,
		})
		if finishErr != nil {
			// 新一轮对话已经跑起来了：这是正常等待，不是收尾失败，保持 pending。
			if errors.Is(finishErr, ErrTaskSessionRunning) || errors.Is(finishErr, ErrTaskFinishing) {
				return
			}
			// 另一个收尾流程（回合结束的回调）已经清完归属：这次没有可做的活，
			// 结算成成功，不能把对方刚做完的收尾改写成失败。
			if errors.Is(finishErr, ErrWorktreeAbsent) {
				s.RecordFinishOutcome(ctx, rootID, taskID, true, "")
				return
			}
			s.RecordFinishOutcome(ctx, rootID, taskID, false, "自动续跑收尾失败："+finishErr.Error())
			return
		}
		s.RecordFinishOutcome(ctx, rootID, taskID, true, "")
	}()
}

// finishPending 读任务事件，判断上一次收尾是否停在可续跑的失败态。
//
// 事件按时间升序（ListEvents）。只看收尾生命周期内的类型：中间的 recordTaskError、
// 状态迁移事件不影响判断。finish_turn_failed 会把连续失败计数清零 —— 那是一次新的
// 用户发起（或自动发起），应该重新获得 finishRetryLimit 次自动续跑机会。
func (s *Service) finishPending(ctx context.Context, store *TaskStore, taskID string) (bool, error) {
	events, err := store.ListEvents(ctx, taskID)
	if err != nil {
		return false, err
	}
	latest := ""
	teardownFailures := 0
	for i := range events {
		switch events[i].Type {
		case "finish_finished":
			latest = "finish_finished"
			teardownFailures = 0
		case "finish_turn_failed":
			latest = "finish_turn_failed"
			teardownFailures = 0
		case "finish_teardown_failed":
			latest = "finish_teardown_failed"
			teardownFailures++
		}
	}
	if latest != "finish_turn_failed" && latest != "finish_teardown_failed" {
		return false, nil
	}
	return teardownFailures < finishRetryLimit, nil
}
