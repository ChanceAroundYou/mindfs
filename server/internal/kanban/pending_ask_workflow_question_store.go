package kanban

import (
	"context"
	"fmt"
	"strings"
)

// EndOpenWorkflowQuestionAsksForRunflowNode 关闭某个节点行上仍开放的合成问题
// 待办（节点被取消/取代时不再可答）。
func (s *PendingAskStore) EndOpenWorkflowQuestionAsksForRunflowNode(ctx context.Context, runflowNodeID, reason string) (int64, error) {
	if err := s.ready(); err != nil {
		return 0, err
	}
	return endWorkflowQuestionAsks(ctx, s.db, runflowNodeID, reason, s.now().UTC().Format(pendingAskTimeLayout))
}

func endWorkflowQuestionAsks(ctx context.Context, q messageQueueExecer, runflowNodeID, reason, nowText string) (int64, error) {
	runflowNodeID = strings.TrimSpace(runflowNodeID)
	if runflowNodeID == "" {
		return 0, fmt.Errorf("%w: runflow node id is required", ErrPendingAskInvalid)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "workflow node ask closed"
	}
	prefix := workflowQuestionToolCallPrefix + runflowNodeID + ":"
	res, err := q.ExecContext(ctx, `
UPDATE pending_asks
SET status = ?, answer_claim_token = '', answer_claimed_by = '',
    answer_claimed_at = '', end_reason = ?, ended_by = ?, ended_at = ?, updated_at = ?
WHERE source = ? AND kind = ? AND status IN (?, ?)
  AND substr(tool_call_id, 1, ?) = ?`,
		string(PendingAskStatusCancelled), reason, string(PendingAskActorController), nowText, nowText,
		string(PendingAskSourceNode), string(PendingAskKindQuestion),
		string(PendingAskStatusPending), string(PendingAskStatusAnswering),
		len(prefix), prefix)
	if err != nil {
		return 0, fmt.Errorf("end workflow question asks for runflow node: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("end workflow question asks for runflow node rows: %w", err)
	}
	return affected, nil
}

// EndOpenWorkflowQuestionAsksForTask 关闭任务上所有仍开放的合成问题待办。
func (s *PendingAskStore) EndOpenWorkflowQuestionAsksForTask(ctx context.Context, taskID, reason string) (int64, error) {
	if err := s.ready(); err != nil {
		return 0, err
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return 0, fmt.Errorf("%w: task id is required", ErrPendingAskInvalid)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "task reopened"
	}
	nowText := s.now().UTC().Format(pendingAskTimeLayout)
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_asks
SET status = ?, answer_claim_token = '', answer_claimed_by = '',
    answer_claimed_at = '', end_reason = ?, ended_by = ?, ended_at = ?, updated_at = ?
WHERE task_id = ? AND source = ? AND kind = ? AND status IN (?, ?)
  AND substr(tool_call_id, 1, ?) = ?`,
		string(PendingAskStatusCancelled), reason, string(PendingAskActorController), nowText, nowText,
		taskID, string(PendingAskSourceNode), string(PendingAskKindQuestion),
		string(PendingAskStatusPending), string(PendingAskStatusAnswering),
		len(workflowQuestionToolCallPrefix), workflowQuestionToolCallPrefix)
	if err != nil {
		return 0, fmt.Errorf("end workflow question asks for task: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("end workflow question asks for task rows: %w", err)
	}
	return affected, nil
}
