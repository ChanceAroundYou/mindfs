package kanban

import (
	"context"
	"encoding/json"
)

// EditRunflowGraph 编辑 Runflow 运行图，并原地重新排队被编辑的未完成节点：
// 保留绑定和历史事件，投影复位后调度自动继续（唤醒 driver）。
// 未完成节点（可重试/失败/跳过）与条件节点可改；running 的 Agent 节点仅允许
// agent/model/effort 配置更新；success 保持冻结。返回编辑后的权威修订号。
func (s *Service) EditRunflowGraph(ctx context.Context, rootID, taskID string, baseRevision int, graph WorkflowDefinition) (int, error) {
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return 0, err
	}
	run, found, err := s.runflowForTask(ctx, store, task.ID)
	if err != nil {
		return 0, err
	}
	if !found || run == nil {
		return 0, ErrRunflowNotFound
	}
	if err := store.editRunflowGraph(ctx, run.ID, baseRevision, graph, s.sessionRunning); err != nil {
		return 0, err
	}
	after, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		return 0, err
	}
	return after.Revision, s.WakeRunflow(ctx, rootID, task.ID, "runflow_edit")
}

// editedRunflowNodeIDs 返回运行图里 JSON 有变化的节点（含新增节点）。
func editedRunflowNodeIDs(old, updated WorkflowDefinition) map[string]bool {
	oldNodes := make(map[string]WorkflowNode, len(old.Nodes))
	for _, n := range old.Nodes {
		oldNodes[n.ID] = n
	}
	changed := map[string]bool{}
	for _, n := range updated.Nodes {
		prev, ok := oldNodes[n.ID]
		if !ok {
			changed[n.ID] = true
			continue
		}
		ob, _ := json.Marshal(prev)
		nb, _ := json.Marshal(n)
		if string(ob) != string(nb) {
			changed[n.ID] = true
		}
	}
	return changed
}
