package kanban

import (
	"context"
	"errors"
	"strings"
)

// beginBuiltInRun 开一轮内置单节点 Workflow：普通留言与显式「不用 workflow」
// 都走这里，不再有直连回落。没有执行端口就显式失败，绝不退回直连。
//
// 与 beginWorkflowRun 同口径：新留言冻结停在 waiting_user 的旧 Run（supersede），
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
	if _, err := s.persistBuiltInRun(ctx, task, body, userActivityID, agentAct, selection); err != nil {
		s.failActivity(ctx, agentAct, err)
	}
	return agentAct, nil
}

// persistBuiltInRun 落库内置 Runflow 并唤醒运行层。图是代码拥有的快照，
// 不走版本目录，也不做参数绑定（{previous_input} 是运行期占位符，由节点执行期解析）。
func (s *ActivityService) persistBuiltInRun(ctx context.Context, task Task, body, userActivityID string, agentAct *TaskActivity, selection TurnSelection) (*WorkflowRun, error) {
	if s.tasks == nil {
		return nil, errors.New("task store unavailable")
	}
	triggerActivityID := strings.TrimSpace(userActivityID)
	if triggerActivityID == "" {
		triggerActivityID = agentAct.ID
	}
	graph := builtinWorkflowGraph(selection, body)
	run := &WorkflowRun{
		ID:             newRunID(),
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
	if err := s.tasks.CreateWorkflowRunAndSetEngine(ctx, run); err != nil {
		return nil, err
	}
	if err := s.activities.SetWorkflowLink(ctx, agentAct.ID, run.ID, ""); err != nil {
		return nil, err
	}
	agentAct.RunID = run.ID
	s.broadcastUpdated(agentAct, map[string]any{"run_id": run.ID})
	if s.executor != nil {
		s.runTurn(ctx, func(ctx context.Context) {
			s.executeWorkflowRun(ctx, task, run, agentAct.ID)
		})
	}
	return run, nil
}
