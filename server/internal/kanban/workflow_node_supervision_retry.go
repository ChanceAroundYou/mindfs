package kanban

import (
	"context"
	"errors"
	"strings"
	"time"
)

// prevAttemptProgress 由代码从前一个 attempt 的会话确定性生成进度摘要：
// 最近正文 + 最近工具调用 + 在途工具，与 brief 注入共用同一组装逻辑
// （nodeProgressView）。Output 摘要兜底：转录读不到时用原行 Output 的
// summary/reason/error——至少别让新尝试对上一轮一无所知。
func (s *Service) prevAttemptProgress(ctx context.Context, rootID string, original NodeRun) string {
	if s == nil || strings.TrimSpace(original.SessionKey) != "" {
		if view := s.nodeProgressView(ctx, rootID, original.SessionKey); view != nil {
			var parts []string
			if view.LatestText != "" {
				parts = append(parts, "最近正文："+view.LatestText)
			}
			if len(view.Calls) > 0 {
				parts = append(parts, "最近工具调用："+strings.Join(view.Calls, "；"))
			}
			if view.InFlightTool != "" {
				parts = append(parts, "仍在途的工具："+view.InFlightTool+"（状态 running，先确认其结果，不要重复启动）")
			}
			if len(parts) > 0 {
				return strings.Join(parts, "\n")
			}
		}
	}
	if summary := strings.TrimSpace(nodeRunText(original, "summary", "reason", "error", "question")); summary != "" {
		return "上一次尝试留下的摘要：" + truncateRouterText(summary, 600)
	}
	return ""
}

// attachPrevAttemptProgress 把前一 attempt 的会话进度（prevAttemptProgress
// 生成）写进新尝试的 Input["prev_attempt_progress"] 并落库，prepareWorkflowNodeAt
// 再拼进 prompt。重试开新会话不带前情时，worker 只能把上一轮做过的事重查
// 一遍（#78）。读失败/为空不挡重试——前情是增益，不是准入条件。
func (s *Service) attachPrevAttemptProgress(ctx context.Context, store *TaskStore, rootID string, original NodeRun, retried *NodeRun) error {
	progress := s.prevAttemptProgress(ctx, rootID, original)
	if progress == "" {
		return nil
	}
	if retried.Input == nil {
		retried.Input = map[string]any{}
	}
	retried.Input["prev_attempt_progress"] = progress
	return store.UpsertWorkflowNodeRun(ctx, *retried)
}

// RetryFailedWorkflowNode 是主动监管的重试端口（ActivityNodeRetrier 的实现）。
// 它只做两件事：幂等检查 + 复用显式重试的既有语义（attempt+1、链接原行、写
// node_retried 账本、重置投影、唤醒 driver）。
//
// 幂等检查是必须的：CreateWorkflowNodeAttempt 内部用 Claim 让「同一 attempt」
// 只建一次行，但账本事件与唤醒是无条件追加的，重放会产生第二条 node_retried。
// 这里以「已经存在 PrevAttemptID = 原行」的下一尝试为判据直接返回。
func (s *Service) RetryFailedWorkflowNode(ctx context.Context, rootID, taskID, nodeRunID, reason string) (NodeRun, error) {
	return s.RetryFailedWorkflowNodeWithSession(ctx, rootID, taskID, nodeRunID, reason, "", "")
}

// RetryFailedWorkflowNodeWithSession is the Router retry path. It verifies the
// requested session belongs to this node before creating attempt+1. Existing
// callers resume the previous binding when available.
func (s *Service) RetryFailedWorkflowNodeWithSession(ctx context.Context, rootID, taskID, nodeRunID, reason, sessionMode, sessionKey string) (NodeRun, error) {
	store, _, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return NodeRun{}, err
	}
	nodeRunID = strings.TrimSpace(nodeRunID)
	if existing, ok, err := supervisionNextAttempt(ctx, store, taskID, nodeRunID); err != nil {
		return NodeRun{}, err
	} else if ok {
		return existing, nil
	}
	if strings.TrimSpace(reason) == "" {
		reason = supervisionRetryReason
	}
	// 撞用量上限的重试不立刻跑：挂到上游给的重置时刻，且由 supervisionRetriesUsed
	// 把这一个 attempt 从重试预算里剔除（节点本身并没有失败第二次）。
	notBefore := ""
	if original, err := store.WorkflowNodeRunByID(ctx, nodeRunID); err == nil {
		if kind, summary := classifySupervisionFailure(original); kind == SupervisionFailureQuota {
			hold := s.RouterConfig().Supervision.QuotaHold
			notBefore = quotaHoldUntil(summary, time.Now().UTC(), hold).Format(time.RFC3339)
		}
	}
	return s.createWorkflowNodeAttemptWithSession(ctx, rootID, taskID, nodeRunID, reason, notBefore, sessionMode, sessionKey, "")
}

func supervisionNextAttempt(ctx context.Context, store *TaskStore, taskID, nodeRunID string) (NodeRun, bool, error) {
	if nodeRunID == "" {
		return NodeRun{}, false, nil
	}
	run, err := store.WorkflowRunForTask(ctx, taskID)
	if err != nil || run == nil {
		return NodeRun{}, false, err
	}
	runs, err := store.ListWorkflowNodeRuns(ctx, run.ID)
	if err != nil {
		return NodeRun{}, false, err
	}
	for _, nr := range runs {
		if nr.PrevAttemptID == nodeRunID {
			return nr, true, nil
		}
	}
	return NodeRun{}, false, nil
}

// resetWorkflowNodeProjection 把重试节点的投影状态和输出清掉（retry/answer/恢复路径共用）。
func (s *Service) resetWorkflowNodeProjection(ctx context.Context, store *TaskStore, runID, nodeID string) error {
	for attempt := 0; attempt < 5; attempt++ {
		run, err := store.WorkflowRunByID(ctx, runID)
		if err != nil {
			return err
		}
		if run.NodeStates == nil {
			run.NodeStates = map[string]string{}
		}
		run.NodeStates[nodeID] = NodeRunPending
		delete(run.NodeOutputs, nodeID)
		err = store.SaveWorkflowRun(ctx, run)
		if errors.Is(err, ErrRunConflict) {
			continue
		}
		return err
	}
	return ErrRunConflict
}

func (s *Service) workflowRunForTask(ctx context.Context, store *TaskStore, taskID string) (*WorkflowRun, bool, error) {
	engine, err := taskEngineOf(ctx, store.db, taskID)
	if err != nil {
		return nil, false, err
	}
	if engine.Engine != EngineWorkflow {
		return nil, false, nil
	}
	if strings.TrimSpace(engine.WorkflowRunID) == "" {
		run, err := store.WorkflowRunForTask(ctx, taskID)
		if errors.Is(err, ErrWorkflowRunNotFound) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		return run, true, nil
	}
	run, err := store.WorkflowRunByID(ctx, engine.WorkflowRunID)
	if err != nil {
		return nil, false, err
	}
	return run, true, nil
}

func (s *Service) appendRunStateEvent(ctx context.Context, store *TaskStore, taskID, eventType, reason string) {
	if store == nil {
		return
	}
	run, found, err := s.workflowRunForTask(ctx, store, taskID)
	if err != nil || !found || run == nil {
		return
	}
	_, _ = store.AppendWorkflowRunEvent(ctx, WorkflowRunEvent{
		RunID: run.ID, Type: eventType, Payload: map[string]any{"reason": strings.TrimSpace(reason)},
	})
}

func (s *Service) ReopenWorkflowNode(ctx context.Context, rootID, taskID, nodeRunID, mode, key string) (NodeRun, error) {
	return s.createWorkflowNodeAttemptWithSession(ctx, rootID, taskID, nodeRunID, "supervisor_reopen", "", mode, key, NodeRunSuccess)
}

func (s *Service) ResumeSelectedNode(ctx context.Context, rootID, taskID string, a RouterAction) error {
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if task.Status == StatusPaused || task.Status == StatusCancelled {
		return ErrWorkflowNodeRunNotActionable
	}
	run, found, err := s.workflowRunForTask(ctx, store, taskID)
	if err != nil {
		return err
	}
	if !found || run.ID != a.RunID {
		return ErrWorkflowNodeRunNotActionable
	}
	node, ok := run.Graph.node(a.NodeID)
	if !ok || node.Kind != NodeKindAgent {
		return ErrWorkflowNodeRunNotActionable
	}
	rows, err := store.ListWorkflowNodeRuns(ctx, run.ID)
	if err != nil {
		return err
	}
	latest := workflowLatestTopLevelNodeRuns(rows)[a.NodeID]
	if latest.ID != a.NodeRunID {
		return ErrWorkflowNodeRunNotActionable
	}
	if err := checkNodeResumePath(run, a.NodeID); err != nil {
		return err
	}
	if latest.ID != "" {
		_, err = s.createWorkflowNodeAttemptWithSession(ctx, rootID, taskID, latest.ID, "resume_selected_skip", "", "", "", NodeRunSkipped)
		return err
	}
	if state := run.NodeStates[a.NodeID]; state != "" && state != NodeRunPending {
		return ErrWorkflowNodeRunNotActionable
	}
	return s.WakeWorkflowRun(ctx, rootID, taskID, "resume_node")
}
