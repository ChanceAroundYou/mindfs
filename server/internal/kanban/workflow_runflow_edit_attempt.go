package kanban

import (
	"context"
	"encoding/json"
)

// EditRunflowGraph 编辑 Runflow 运行图，并为被编辑的未完成节点开新 NodeRun attempt：
// 旧 attempt 与 Session 历史保留，投影复位后调度自动继续（唤醒 driver）。
// running/queued 节点冻结（必须先停），success/skipped 不可变，删除有记录的节点拒绝。
// 返回编辑完成后的权威修订号（编辑 +1；每个新建 attempt 的投影复位再 +1）。
func (s *Service) EditRunflowGraph(ctx context.Context, rootID, taskID string, baseRevision int, graph WorkflowDefinition) (int, error) {
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return 0, err
	}
	run, found, err := s.workflowRunForTask(ctx, store, task.ID)
	if err != nil {
		return 0, err
	}
	if !found || run == nil {
		return 0, ErrWorkflowRunNotFound
	}
	changed := editedRunflowNodeIDs(run.Graph, graph)
	if err := store.EditWorkflowRunGraph(ctx, run.ID, baseRevision, graph); err != nil {
		return 0, err
	}
	rows, err := store.ListWorkflowNodeRuns(ctx, run.ID)
	if err != nil {
		return 0, err
	}
	for _, node := range graph.Nodes {
		if !changed[node.ID] {
			continue
		}
		latest, ok := latestTopLevelAttempt(rows, node.ID)
		if !ok || !runflowEditRetryable(latest.Status) {
			continue
		}
		if _, err := s.createWorkflowNodeAttempt(ctx, rootID, task.ID, latest.ID, "runflow_edit", ""); err != nil {
			return 0, err
		}
	}
	after, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		return 0, err
	}
	return after.Revision, s.WakeWorkflowRun(ctx, rootID, task.ID, "runflow_edit")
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
func latestTopLevelAttempt(rows []NodeRun, nodeID string) (NodeRun, bool) {
	var latest NodeRun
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
	case NodeRunFail, NodeRunCancelled, NodeRunUnknown, NodeRunWaitingUser:
		return true
	}
	return false
}

// runflowRetryableTopLevelNodes 返回运行图里最新顶层 attempt 可重试的节点集合，
// 供 EditWorkflowRunGraph 放宽冻结判定使用（patch 路径保持更严格，不共享）。
func runflowRetryableTopLevelNodes(rows []NodeRun) map[string]bool {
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
