package kanban

import (
	"context"
	"encoding/json"
)

// EditRunflowGraph 编辑 Runflow 运行图，并原地重新排队被编辑的未完成节点：
// 保留绑定和历史事件，投影复位后调度自动继续（唤醒 driver）。
// 未完成节点（可重试/失败/跳过）与条件节点可改；running 的 Agent 节点仅允许
// agent/model 配置更新；success 保持冻结。返回编辑后的权威修订号。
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

// latestTopLevelAttempt 取该节点 attempt 最大的顶层行（loop 内层行不参与）。
func latestTopLevelAttempt(rows []RunflowNode, nodeID string) (RunflowNode, bool) {
	var latest RunflowNode
	found := false
	for _, r := range rows {
		if r.NodeID != nodeID || r.LoopPath != "" {
			continue
		}
		if !found || r.Attempt > latest.Attempt {
			latest, found = r, true
		}
	}
	return latest, found
}

// runflowEditRetryable 是「编辑后能重开一轮」的状态口径，与 createWorkflowNodeAttempt
// 的可重试集合一致：fail / cancelled / unknown / waiting_user。running 必须先停，
// success/skipped 是结论，不可变。
func runflowEditRetryable(status string) bool {
	switch status {
	case RunflowNodeFail, RunflowNodeCancelled, RunflowNodeUnknown, RunflowNodeWaitingUser:
		return true
	}
	return false
}

// runflowRetryableTopLevelNodes 返回运行图里最新顶层 attempt 可重试的节点集合，
// 供 EditRunflowGraph 放宽冻结判定使用（patch 路径保持更严格，不共享）。
func runflowRetryableTopLevelNodes(rows []RunflowNode) map[string]bool {
	editable := map[string]bool{}
	for _, r := range rows {
		if r.LoopPath != "" {
			continue
		}
		latest, ok := latestTopLevelAttempt(rows, r.NodeID)
		if ok && runflowEditRetryable(latest.Status) {
			editable[r.NodeID] = true
		}
	}
	return editable
}
