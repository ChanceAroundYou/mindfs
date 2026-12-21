package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// G-WTQ 退役：新运行时的启动不再创建 AgentReply 占位行。结构化启动入口与
// 旧 beginBuiltInRun/beginRunflowVersion 的顺序对齐：先冻结旧 Run（supersede），
// 再查执行档与熔断，最后落库并唤醒执行器。失败直接返回错误——没有占位行可
// 写回原因，原因由 Router 决策的 error 字段携带。

// pickRunID 返回给定的 Run ID；为空时随机生成（旧调用方传空串）。
func pickRunID(runID string) string {
	if id := strings.TrimSpace(runID); id != "" {
		return id
	}
	return newRunID()
}

// prepareUserTurnGuard 冻结上一轮：交给状态机端口。旧路径把拒绝原因写回占位行；
// 结构化启动没有行，直接返回错误。
func (s *ActivityService) prepareUserTurnGuard(ctx context.Context, task Task, supersede bool) error {
	if s == nil || s.lifecycle == nil {
		return nil
	}
	return s.lifecycle.PrepareNewUserTurn(ctx, task, supersede)
}

// beginBuiltInTurnStructured 开一轮内置单节点 Workflow（新运行时）。runID 由启动
// 账本确定性派生；Run 行是唯一启动/存活证据，不写 task_activities。
func (s *ActivityService) beginBuiltInTurnStructured(
	ctx context.Context,
	task Task,
	body, userActivityID string,
	selection TurnSelection,
	runID string,
) error {
	if err := s.prepareUserTurnGuard(ctx, task, true); err != nil {
		return err
	}
	if s.executor == nil {
		return errors.New("workflow executor not configured")
	}
	if errMsg := s.recentSameFailure(ctx, task.ID); errMsg != "" {
		return fmt.Errorf("本轮停投：同一错误已连续 %d 次（%s）。这类错误重试也不会成功，继续开新 Run 只会重复失败；修好后再发一条。",
			nonRetryableTripThreshold, errMsg)
	}
	_, err := s.persistBuiltInRun(ctx, task, body, userActivityID, nil, selection, runID)
	return err
}

// beginRunflowVersionStructured 起 run_workflow 指定的 Workflow（新运行时）。
// 版本由调用方在进入启动闭包后解析（只属于真正启动），本函数只落库与唤醒。
func (s *ActivityService) beginRunflowVersionStructured(
	ctx context.Context,
	task Task,
	version WorkflowVersion,
	userActivityID string,
	sessionMode string,
	runID string,
) error {
	if err := s.prepareUserTurnGuard(ctx, task, true); err != nil {
		return err
	}
	_, err := s.persistRunflow(ctx, task, version, userActivityID, nil, sessionMode, runID)
	return err
}
