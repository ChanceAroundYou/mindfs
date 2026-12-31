package mindfs

import (
	"context"
	"errors"
	"strings"
	"time"
)

// prevAttemptProgress 由代码从前一轮的会话确定性生成进度摘要：
// 最近正文 + 最近工具调用 + 在途工具，与 brief 注入共用同一组装逻辑
// （nodeProgressView）。Output 摘要兜底：转录读不到时用原行 Output 的
// summary/reason/error——至少别让新一轮对上一轮一无所知。
func (s *Service) prevAttemptProgress(ctx context.Context, rootID string, original RunflowNode) string {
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
	if summary := strings.TrimSpace(runflowNodeText(original, "summary", "reason", "error", "question")); summary != "" {
		return "上一次执行留下的摘要：" + truncateRouterText(summary, 600)
	}
	return ""
}

// RetryFailedWorkflowNode 是主动监管的重试端口（ActivityNodeRetrier 的实现）。
// 已领取的重试直接返回原节点，不重复发出重试事件。
func (s *Service) RetryFailedWorkflowNode(ctx context.Context, rootID, taskID, runflowNodeID, reason string) (RunflowNode, error) {
	return s.RetryFailedWorkflowNodeWithSession(ctx, rootID, taskID, runflowNodeID, reason, "", "")
}

// RetryFailedWorkflowNodeWithSession is the Router retry path. It verifies the
// requested session belongs to this node before requeueing the row in place.
// Existing callers resume the previous binding when available.
func (s *Service) RetryFailedWorkflowNodeWithSession(ctx context.Context, rootID, taskID, runflowNodeID, reason, sessionMode, sessionKey string) (RunflowNode, error) {
	return s.retrySupervisedNode(ctx, rootID, taskID, runflowNodeID, reason, sessionMode, sessionKey, nil)
}

func (s *Service) retrySupervisedNode(ctx context.Context, rootID, taskID, runflowNodeID, reason, sessionMode, sessionKey string, correction *projectNodeCorrection) (RunflowNode, error) {
	store, _, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return RunflowNode{}, err
	}
	runflowNodeID = strings.TrimSpace(runflowNodeID)
	if existing, ok, err := supervisionAlreadyRetried(ctx, store, taskID, runflowNodeID); err != nil {
		return RunflowNode{}, err
	} else if ok {
		if correction != nil {
			return RunflowNode{}, ErrProjectActionSubmitConflict
		}
		return existing, nil
	}
	if strings.TrimSpace(reason) == "" {
		reason = supervisionRetryReason
	}
	// 撞用量上限的重试不立刻跑：挂到上游给的重置时刻，且由 supervisionRetriesUsed
	// 把这一次重排从重试预算里剔除（节点本身并没有失败第二次）。
	notBefore := ""
	if original, err := store.RunflowNodeByID(ctx, runflowNodeID); err == nil {
		if kind, summary := classifySupervisionFailure(original); kind == SupervisionFailureQuota {
			hold := s.RouterConfig().Supervision.QuotaHold
			notBefore = quotaHoldUntil(summary, time.Now().UTC(), hold).Format(time.RFC3339)
		}
	}
	return s.retryWorkflowNodeBound(ctx, rootID, taskID, runflowNodeID, reason, notBefore, sessionMode, sessionKey, "", correction)
}

// supervisionAlreadyRetried 报告该节点行是否已经被重排过（就地重排，execution_gen
// 已推进且行处于活状态/已成功），避免监管端口重复发出重试。
func supervisionAlreadyRetried(ctx context.Context, store *TaskStore, taskID, runflowNodeID string) (RunflowNode, bool, error) {
	if runflowNodeID == "" {
		return RunflowNode{}, false, nil
	}
	run, err := store.RunflowForTask(ctx, taskID)
	if err != nil || run == nil {
		return RunflowNode{}, false, err
	}
	runs, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return RunflowNode{}, false, err
	}
	for _, nr := range runs {
		if nr.ID == runflowNodeID && nr.ExecutionGen > 0 && (nr.Status == RunflowNodeRunning || nr.Status == RunflowNodePending || nr.Status == RunflowNodeSuccess) {
			return nr, true, nil
		}
	}
	return RunflowNode{}, false, nil
}

// resetWorkflowNodeProjection 把重试节点的投影状态和输出清掉（retry/answer/恢复路径共用）。
func (s *Service) resetWorkflowNodeProjection(ctx context.Context, store *TaskStore, runID, nodeID string) error {
	for attempt := 0; attempt < 5; attempt++ {
		run, err := store.RunflowByID(ctx, runID)
		if err != nil {
			return err
		}
		if run.NodeStates == nil {
			run.NodeStates = map[string]string{}
		}
		run.NodeStates[nodeID] = RunflowNodePending
		delete(run.NodeOutputs, nodeID)
		err = store.SaveRunflow(ctx, run)
		if errors.Is(err, ErrRunConflict) {
			continue
		}
		return err
	}
	return ErrRunConflict
}

func (s *Service) runflowForTask(ctx context.Context, store *TaskStore, taskID string) (*Runflow, bool, error) {
	engine, err := taskEngineOf(ctx, store.db, taskID)
	if err != nil {
		return nil, false, err
	}
	if engine.Engine != EngineWorkflow {
		return nil, false, nil
	}
	if strings.TrimSpace(engine.RunflowID) == "" {
		run, err := store.RunflowForTask(ctx, taskID)
		if errors.Is(err, ErrRunflowNotFound) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		return run, true, nil
	}
	run, err := store.RunflowByID(ctx, engine.RunflowID)
	if err != nil {
		return nil, false, err
	}
	return run, true, nil
}

func (s *Service) appendRunStateEvent(ctx context.Context, store *TaskStore, taskID, eventType, reason string) {
	if store == nil {
		return
	}
	run, found, err := s.runflowForTask(ctx, store, taskID)
	if err != nil || !found || run == nil {
		return
	}
	_, _ = store.AppendRunflowEvent(ctx, RunflowEvent{
		RunID: run.ID, Type: eventType, Payload: map[string]any{"reason": strings.TrimSpace(reason)},
	})
}

func (s *Service) ReopenWorkflowNode(ctx context.Context, rootID, taskID, runflowNodeID, mode, key string) (RunflowNode, error) {
	return s.retryWorkflowNodeWithSession(ctx, rootID, taskID, runflowNodeID, "supervisor_reopen", "", mode, key, RunflowNodeSuccess)
}

func (s *Service) ResumeSelectedNode(ctx context.Context, rootID, taskID string, a RouterAction) error {
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if task.Status == StatusCancelled {
		return ErrRunflowNodeNotActionable
	}
	run, found, err := s.runflowForTask(ctx, store, taskID)
	if err != nil {
		return err
	}
	if !found || run.ID != a.RunID {
		return ErrRunflowNodeNotActionable
	}
	node, ok := run.Graph.node(a.NodeID)
	if !ok || node.Kind != NodeKindAgent {
		return ErrRunflowNodeNotActionable
	}
	rows, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return err
	}
	latest := workflowLatestTopLevelRunflowNodes(rows)[a.NodeID]
	if latest.ID != a.RunflowNodeID {
		return ErrRunflowNodeNotActionable
	}
	if err := checkNodeResumePath(run, a.NodeID); err != nil {
		return err
	}
	if latest.ID != "" {
		if latest.Status != RunflowNodeSkipped && latest.Status != RunflowNodePending {
			return ErrRunflowNodeNotActionable
		}
		_, err = s.retryWorkflowNodeWithSession(ctx, rootID, taskID, latest.ID, "resume_selected", "", a.SessionMode, a.BoundSessionKey, latest.Status)
		return err
	}
	if state := run.NodeStates[a.NodeID]; state != "" && state != RunflowNodePending {
		return ErrRunflowNodeNotActionable
	}
	return s.WakeRunflow(ctx, rootID, taskID, "resume_node")
}
