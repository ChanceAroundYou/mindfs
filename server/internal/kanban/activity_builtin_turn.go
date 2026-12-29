package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// beginBuiltInRun 开一轮内置单节点 Workflow：普通留言与显式「不用 workflow」
// 都走这里，不再有直连回落。没有执行端口就显式失败，绝不退回直连。
//
// 与 beginRunflow 同口径：新留言冻结停在 waiting_user 的旧 Run（supersede），
// 执行档是本轮运行参数（写进 Runflow 快照），会话默认并入任务主会话。
func (s *ActivityService) beginBuiltInRun(ctx context.Context, task Task, body, userActivityID string, placeholder *TaskActivity, choice string, selection TurnSelection) (*TaskActivity, error) {
	agentAct, err := s.ensureAgentActivity(ctx, task, choice, placeholder)
	if err != nil {
		return nil, err
	}
	if guardErr := s.prepareUserTurn(ctx, task, true, agentAct); guardErr != nil {
		return agentAct, nil
	}
	if s.executor == nil {
		s.failActivity(ctx, agentAct, errors.New("workflow executor not configured"))
		return agentAct, nil
	}
	if errMsg := s.recentSameFailure(ctx, task.ID); errMsg != "" {
		s.failActivity(ctx, agentAct, fmt.Errorf(
			"本轮停投：同一错误已连续 %d 次（%s）。这类错误重试也不会成功，继续开新 Run 只会重复失败；修好后再发一条。",
			nonRetryableTripThreshold, errMsg))
		return agentAct, nil
	}
	if _, err := s.persistBuiltInRun(ctx, task, body, userActivityID, agentAct, selection, ""); err != nil {
		s.failActivity(ctx, agentAct, err)
	}
	return agentAct, nil
}

// recentSameFailure 返回任务当前被熔断的错误文本；没有熔断返回空串。
func (s *ActivityService) recentSameFailure(ctx context.Context, taskID string) string {
	if s.tasks == nil {
		return ""
	}
	return s.tasks.RecentSameFailure(ctx, taskID)
}

// resolveBuiltInSelection 补齐本轮缺的执行档：没有显式 Agent 时沿用任务最近一次
// 真正执行过的档。缺 Agent 的图会在执行期以 "agent required" 立刻失败，而失败又会
// 触发下一次 Router 回合再开一个 Run，形成「一直报错、一直开新」的循环。
// 只在 Agent 为空时兜底，显式选择永远优先。
func (s *ActivityService) resolveBuiltInSelection(ctx context.Context, taskID string, selection TurnSelection) TurnSelection {
	if strings.TrimSpace(selection.Agent) != "" || s.tasks == nil {
		return selection
	}
	agent, model, err := s.tasks.LatestTaskAgentSelection(ctx, taskID)
	if err != nil {
		return selection
	}
	if strings.TrimSpace(agent) != "" {
		selection.Agent = agent
	}
	if strings.TrimSpace(selection.Model) == "" && strings.TrimSpace(model) != "" {
		selection.Model = model
	}
	return selection
}

// persistBuiltInRun 落库内置 Runflow 并唤醒运行层。图是代码拥有的快照，
// 不走版本目录，也不做参数绑定（{previous_input} 是运行期占位符，由节点执行期解析）。
//
// runID 为空时随机生成（旧调用方）；结构化启动传入确定性 ID（routeLaunchRunID）。
// agentAct 为 nil 时不写活动行链接与广播（G-WTQ 退役：新运行时没有占位行）。
func (s *ActivityService) persistBuiltInRun(ctx context.Context, task Task, body, userActivityID string, agentAct *TaskActivity, selection TurnSelection, runID string) (*Runflow, error) {
	if s.tasks == nil {
		return nil, errors.New("task store unavailable")
	}
	triggerActivityID := strings.TrimSpace(userActivityID)
	if triggerActivityID == "" && agentAct != nil {
		triggerActivityID = agentAct.ID
	}
	selection = s.resolveBuiltInSelection(ctx, task.ID, selection)
	if ctx.Value(ordinaryLaunchKey{}) != nil {
		// The executor reads literal user text from the committed launch receipt.
		body = ""
	}
	graph := builtinWorkflowGraph(selection, body)
	run := &Runflow{
		ID:             pickRunID(runID),
		TaskID:         task.ID,
		WorkflowID:     WorkflowBuiltInID,
		Revision:       1,
		Graph:          graph,
		TriggeredBy:    WorkflowTriggeredByUser,
		ActivityID:     triggerActivityID,
		NodeStates:     map[string]string{},
		NodeOutputs:    map[string]map[string]any{},
		SelectedRoutes: map[string]string{},
		LoopState:      map[string]*LoopState{},
		LoopExitExpr:   map[string]string{},
	}
	if s.branch != nil {
		branch, err := s.branch(ctx, task, graph)
		if err != nil {
			return nil, err
		}
		run.IntegrationBranch = branch
	}
	if err := s.tasks.CreateRunflowAndSetEngine(ctx, run); err != nil {
		return nil, err
	}
	activityID := ""
	if agentAct != nil {
		if err := s.activities.SetWorkflowLink(ctx, agentAct.ID, run.ID, ""); err != nil {
			return nil, err
		}
		agentAct.RunID = run.ID
		s.broadcastUpdated(agentAct, map[string]any{"runflow_id": run.ID})
		activityID = agentAct.ID
	}
	if s.executor != nil && !ordinaryPermitStart(ctx) {
		s.runTurn(ctx, func(ctx context.Context) {
			s.executeRunflow(ctx, task, run, activityID)
		})
	}
	return run, nil
}
