package kanban

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	SessionOpBind    = "bind"
	SessionOpUnbind  = "unbind"
	SessionOpNew     = "new_session"
	SessionOpRestore = "restore_history"
)

func normalizeNodeSessionOperation(raw string) (string, error) {
	operation := strings.TrimSpace(raw)
	if operation == "" {
		return SessionOpBind, nil
	}
	switch operation {
	case SessionOpBind, SessionOpUnbind, SessionOpNew, SessionOpRestore:
		return operation, nil
	default:
		return "", fmt.Errorf("set_node_session: unknown operation %q", operation)
	}
}

// ApplyWorkflowNodeSessionOperationForRouter implements explicit session
// unbind / create-and-bind / bind / restore. Switching a running node first
// asks the adapter to stop its live turn under a bounded timeout; the binding
// version advances afterwards so late results from the old session are rejected.
func (s *Service) ApplyWorkflowNodeSessionOperationForRouter(ctx context.Context, rootID, taskID, nodeID, operation, sessionKey, reason string) error {
	return s.ApplyRunNodeSession(ctx, rootID, taskID, "", nodeID, operation, sessionKey, reason)
}

// ApplyRunNodeSession scopes UI actions to the displayed run. Router callers
// retain the stricter lifecycle rules and task-wide session selection.
func (s *Service) ApplyRunNodeSession(ctx context.Context, rootID, taskID, runID, nodeID, operation, sessionKey, reason string) error {
	if s == nil {
		return errors.New("kanban service not configured")
	}
	op, err := normalizeNodeSessionOperation(operation)
	if err != nil {
		return err
	}
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if isTerminalStatus(task.Status) {
		return fmt.Errorf("%w: task is %s", ErrRunflowNodeNotActionable, task.Status)
	}
	nodeID, sessionKey = strings.TrimSpace(nodeID), strings.TrimSpace(sessionKey)
	if nodeID == "" {
		return errors.New("node id required")
	}
	run, found, err := s.runflowForTask(ctx, store, task.ID)
	if err != nil {
		return err
	}
	if !found || run == nil {
		return fmt.Errorf("%w: task has no workflow run", ErrRunflowNodeNotActionable)
	}
	if runID != "" && run.ID != runID {
		return ErrRunflowNodeNotActionable
	}
	node, err := requireAgentNode(run, nodeID)
	if err != nil {
		return err
	}
	rows, err := store.WorkflowNodesWithHistory(ctx, run.ID)
	if err != nil {
		return err
	}
	latest, ok := latestTopLevelRow(rows, nodeID)
	if !ok {
		return fmt.Errorf("%w: node %s has no run row to bind", ErrRunflowNodeNotActionable, nodeID)
	}
	if (runID == "" && latest.Status == RunflowNodeSuccess) || latest.Status == RunflowNodeSkipped {
		return fmt.Errorf("%w: 节点 %s 已成功收尾，不能重绑会话", ErrRunflowNodeNotActionable, nodeID)
	}
	if op == SessionOpUnbind {
		if err := s.interruptRunningNodeForSessionSwitch(ctx, rootID, store, run, latest, reason); err != nil {
			return err
		}
		if err := store.RebindWorkflowNodeSessionForRouter(ctx, latest, "", reason, true); err != nil {
			return err
		}
		return nil
	}
	if op == SessionOpRestore {
		if sessionKey == "" {
			return errors.New("restore_history requires session_key")
		}
		inHistory := false
		for _, key := range latest.SessionHistory {
			if key == sessionKey {
				inHistory = true
				break
			}
		}
		if !inHistory {
			return fmt.Errorf("%w: session %s is not in node %s history", ErrRunflowNodeNotActionable, sessionKey, nodeID)
		}
	}
	if op == SessionOpBind {
		if sessionKey == "" {
			return errors.New("node id and session key required")
		}
		if runID != "" {
			found := false
			for _, row := range rows {
				if row.SessionKey == sessionKey || slices.Contains(row.SessionHistory, sessionKey) {
					found = true
					break
				}
			}
			if !found {
				return ErrRunflowNodeNotActionable
			}
		} else if err := s.requireTaskSession(ctx, store, task.ID, sessionKey); err != nil {
			return err
		}
	}
	if err := s.interruptRunningNodeForSessionSwitch(ctx, rootID, store, run, latest, reason); err != nil {
		return err
	}
	if op == SessionOpNew {
		created, err := s.createSessionForNode(ctx, store, run, node, latest)
		if err != nil {
			return err
		}
		sessionKey = created
	}
	if op == SessionOpBind && strings.TrimSpace(latest.SessionKey) == sessionKey {
		return nil
	}
	if err := store.RebindWorkflowNodeSessionForRouter(ctx, latest, sessionKey, reason, true); err != nil {
		return err
	}
	return nil
}

func (s *Service) requireTaskSession(ctx context.Context, store *TaskStore, taskID, sessionKey string) error {
	related, err := store.TaskRelatedSessionKeys(ctx, taskID)
	if err != nil {
		return err
	}
	for _, key := range related {
		if key == sessionKey {
			return nil
		}
	}
	return fmt.Errorf("%w: session %s does not belong to this task", ErrRunflowNodeNotActionable, sessionKey)
}

func (s *Service) interruptRunningNodeForSessionSwitch(ctx context.Context, rootID string, store *TaskStore, run *Runflow, latest RunflowNode, reason string) error {
	if latest.Status != RunflowNodeRunning {
		return nil
	}
	if strings.TrimSpace(latest.SessionKey) == "" {
		return nil
	}
	canceller := s.workflowCancellerFor(rootID)
	if canceller == nil {
		return fmt.Errorf("%w: node %s is running and no turn canceller is available", ErrRunflowNodeNotActionable, latest.NodeID)
	}
	timeout := s.workflowCancelTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	cancelCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := canceller.CancelWorkflowNode(cancelCtx, latest); err != nil {
		return fmt.Errorf("中断节点 %s 的运行回合失败: %w", latest.NodeID, err)
	}
	return nil
}

func (s *Service) createSessionForNode(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, latest RunflowNode) (string, error) {
	runner := s.workflowNodeRunner()
	if runner == nil {
		return "", errors.New("new_session requires a workflow node runner")
	}
	row := latest
	row.SessionKey = ""
	row.Input = cloneWorkflowOutput(latest.Input)
	if row.Input == nil {
		row.Input = map[string]any{}
	}
	row.Input[workflowNodeSessionModeKey] = RouterSessionModeNew
	exec, err := s.PrepareWorkflowNode(ctx, store, run, node, row)
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(exec.RunflowNode.SessionKey)
	if key == "" {
		key = strings.TrimSpace(exec.BoundSessionKey)
	}
	if key == "" {
		return "", errors.New("new_session: runner returned an empty session key")
	}
	return key, nil
}
