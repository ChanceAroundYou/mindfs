package kanban

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// WorkflowNodeCanceller stops the Agent turn behind one running RunflowNode. It is
// separate from the Runner so a test/legacy wiring can omit it: cancellation
// still persists the terminal state and never waits unbounded for the adapter.
type WorkflowNodeCanceller interface {
	CancelWorkflowNode(ctx context.Context, runflowNode RunflowNode) error
}

// workflowDrive is the per-task single-flight token. A driver is one goroutine
// that repeatedly reloads the authoritative run; duplicate triggers set pending
// instead of starting a second concurrent turn.
type workflowDrive struct {
	pending bool
	cancel  context.CancelFunc
	done    chan struct{}
}

func (s *Service) SetWorkflowNodeCanceller(c WorkflowNodeCanceller) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.WorkflowNodeCancellerPort = c
	s.mu.Unlock()
}

// SetWorkflowNodeCancellerForRoot binds a root-aware adapter. A RunflowNode has no
// root column, and cancelling a session needs the root's session manager; the
// per-root map keeps that attribution without adding a persisted field.
func (s *Service) SetWorkflowNodeCancellerForRoot(rootID string, c WorkflowNodeCanceller) {
	if s == nil || strings.TrimSpace(rootID) == "" {
		return
	}
	s.mu.Lock()
	if s.workflowCancellers == nil {
		s.workflowCancellers = map[string]WorkflowNodeCanceller{}
	}
	s.workflowCancellers[strings.TrimSpace(rootID)] = c
	s.mu.Unlock()
}

func (s *Service) workflowCancellerFor(rootID string) WorkflowNodeCanceller {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.workflowCancellers[strings.TrimSpace(rootID)]; c != nil {
		return c
	}
	return s.WorkflowNodeCancellerPort
}

func workflowDriveKey(rootID, taskID string) string {
	return strings.TrimSpace(rootID) + "\x00" + strings.TrimSpace(taskID)
}

// WakeRunflow is the Router's write-side entry: every approved trigger
// (comment, migration, RunNow, resume, startup reconciliation, agent report)
// funnels here. Exactly one driver runs per task; a duplicate wake marks the
// current driver to re-read state once more instead of racing a second turn.
func (s *Service) WakeRunflow(ctx context.Context, rootID, taskID, cause string) error {
	if s == nil {
		return errors.New("kanban service not configured")
	}
	rootID = strings.TrimSpace(rootID)
	taskID = strings.TrimSpace(taskID)
	if rootID == "" || taskID == "" {
		return errors.New("root id and task id required")
	}
	key := workflowDriveKey(rootID, taskID)
	s.mu.Lock()
	if s.workflowDrives == nil {
		s.workflowDrives = map[string]*workflowDrive{}
	}
	if d := s.workflowDrives[key]; d != nil {
		d.pending = true
		s.mu.Unlock()
		return nil
	}
	// The driver outlives the inbound request: an HTTP handler returning or a
	// websocket read loop moving on must not cancel an in-flight workflow step.
	driveCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	d := &workflowDrive{cancel: cancel, done: make(chan struct{})}
	s.workflowDrives[key] = d
	s.mu.Unlock()
	go s.driveRunflow(driveCtx, key, rootID, taskID, cause)
	return nil
}

// WaitRunflowIdle waits until no driver is running for the task. It exists
// for deterministic tests and operator flows that need to observe a quiescent
// run; it never starts work itself.
func (s *Service) WaitRunflowIdle(ctx context.Context, rootID, taskID string) error {
	key := workflowDriveKey(rootID, taskID)
	for {
		s.mu.Lock()
		d := s.workflowDrives[key]
		s.mu.Unlock()
		if d == nil {
			return nil
		}
		select {
		case <-d.done:
			// A new trigger may have installed a new driver right after this one
			// closed; loop until the registry is genuinely empty.
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *Service) driveRunflow(ctx context.Context, key, rootID, taskID, cause string) {
	for {
		if ctx.Err() == nil {
			store, err := s.taskStore(rootID)
			if err != nil {
				log.Printf("[kanban/workflow] drive.store root=%s task=%s cause=%s err=%v", rootID, taskID, cause, err)
			} else if err := s.AdvanceRunflow(ctx, store, taskID); err != nil && ctx.Err() == nil {
				log.Printf("[kanban/workflow] drive.advance root=%s task=%s cause=%s err=%v", rootID, taskID, cause, err)
			}
		}
		s.mu.Lock()
		d := s.workflowDrives[key]
		if ctx.Err() == nil && d != nil && d.pending {
			d.pending = false
			s.mu.Unlock()
			continue
		}
		if d != nil {
			delete(s.workflowDrives, key)
			close(d.done)
		}
		s.mu.Unlock()
		return
	}
}

// PauseRunflow 是操作员暂停：先停执行层（打断在飞回合、冻结本轮投影），
// 最后把任务头落成 paused。paused 是中间态，resume 会为被打断的节点重开尝试。
func (s *Service) PauseRunflow(ctx context.Context, rootID, taskID, reason string) error {
	return s.stopRunflow(ctx, rootID, taskID, reason, "task_paused", StatusPaused, false)
}

// ResumeRunflow requires a non-terminal task, marks it running and wakes
// the same run. The driver reloads the run and continues from persisted state.
func (s *Service) ResumeRunflow(ctx context.Context, rootID, taskID, reason string) error {
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if isTerminalStatus(task.Status) {
		return fmt.Errorf("%w: task is terminal (%s)", ErrRunflowNodeNotActionable, task.Status)
	}
	if _, err := s.setTaskStatus(ctx, rootID, task.ID, StatusRunning, "resumed", reason, false); err != nil {
		return err
	}
	s.resumeWorkflowReply(ctx, store, task.ID)
	s.appendRunStateEvent(ctx, store, task.ID, WorkflowEventRunResumed, reason)
	return s.WakeRunflow(ctx, rootID, task.ID, "resume")
}

// CancelRunflow is the operator stop. Ordering matters:
//  1. ask the adapter to cancel each in-flight turn (bounded);
//  2. mark open rows cancelled while they are still observable as open, so the
//     finishing callback cannot rewrite a cancelled row into a different result;
//  3. cancel the driver context so no further node is claimed;
//  4. project the run + task, block unconsumed comments, and leave the worktree
//     alone (lifecycle cleanup is a separate decision).
func (s *Service) CancelRunflow(ctx context.Context, rootID, taskID, reason string) error {
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if isTerminalStatus(task.Status) {
		return nil
	}
	run, found, err := s.runflowForTask(ctx, store, task.ID)
	if err != nil {
		return err
	}
	if !found {
		// The binding says legacy (or is inconsistent); still honour the stop.
		if err := store.UpdateTaskStatus(ctx, task.ID, StatusCancelled, true); err != nil {
			return err
		}
		s.notifyCancelledCard(ctx, task, reason)
		_ = store.BlockWorkflowCommentQueue(ctx, task.ID)
		s.broadcastTask(ctx, store, task.ID)
		return nil
	}
	if err := s.cancelOpenRunflowNodes(ctx, rootID, store, run.ID, reason); err != nil {
		return err
	}
	s.stopWorkflowDriver(rootID, task.ID)
	// Re-scan after cancelling the driver: a step that committed its claim in
	// the window between the first list and ctx cancellation is not in the
	// first snapshot. It is now observable and must be cancelled while open,
	// otherwise a late callback could rewrite it after the operator stopped.
	if err := s.cancelOpenRunflowNodes(ctx, rootID, store, run.ID, reason); err != nil {
		return err
	}
	if err := s.projectRunCancelled(ctx, store, run.ID, reason); err != nil {
		return err
	}
	if err := store.UpdateTaskStatus(ctx, task.ID, StatusCancelled, true); err != nil {
		return err
	}
	s.notifyCancelledCard(ctx, task, reason)
	// projectRunCancelled 在另一次加载里写回新的 NodeStates，这里的 run 仍是
	// 取消前的快照。settleWorkflowReply 用 run 判断「节点是否全部终态」，过期
	// 快照会让它以为还有 running 节点而直接返回，绑定回复就永远停在 running。
	// 投影与任务状态落库之后重读一次再结算。
	if fresh, ok, err := s.runflowForTask(ctx, store, task.ID); err == nil && ok {
		run = fresh
	}
	s.settleWorkflowReply(ctx, store, run)
	_ = store.AddEvent(ctx, TaskEvent{
		ID: newID("event"), TaskID: task.ID, Type: "cancelled",
		Payload: eventPayload(map[string]any{"reason": strings.TrimSpace(reason)}), CreatedAt: time.Now().UTC(),
	})
	if err := store.BlockWorkflowCommentQueue(ctx, task.ID); err != nil {
		return err
	}
	s.broadcastTask(ctx, store, task.ID)
	return nil
}

// finishRunflowByOperator implements D7's per-verb mapping for Complete and
// Fail. Both are human assertions about the task, not agent results, so they
// stop open Agent turns and freeze the run the same way cancel does, while the
// persisted terminal outcome is success/fail rather than cancelled. The run's
// historical RunflowNodes are never rewritten, and the worktree is left alone.
func (s *Service) finishRunflowByOperator(ctx context.Context, rootID, taskID, status, taskEvent, runEvent, reason string) (TaskDetail, error) {
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return TaskDetail{}, err
	}
	if isTerminalStatus(task.Status) {
		return store.GetDetail(ctx, task.ID)
	}
	run, found, err := s.runflowForTask(ctx, store, task.ID)
	if err != nil {
		return TaskDetail{}, err
	}
	if !found {
		return TaskDetail{}, fmt.Errorf("%w: task has no workflow run", ErrRunflowNodeNotActionable)
	}
	if err := s.cancelOpenAgentRunflowNodes(ctx, rootID, store, run.ID, reason); err != nil {
		return TaskDetail{}, err
	}
	s.stopWorkflowDriver(rootID, task.ID)
	// Same post-stop re-scan as CancelRunflow: a claim that committed in the
	// cancellation window must not survive the operator's terminal outcome.
	if err := s.cancelOpenAgentRunflowNodes(ctx, rootID, store, run.ID, reason); err != nil {
		return TaskDetail{}, err
	}
	if _, err := store.AppendRunflowEvent(ctx, RunflowEvent{
		RunID: run.ID, Type: runEvent,
		Payload: map[string]any{"reason": strings.TrimSpace(reason)},
	}); err != nil {
		return TaskDetail{}, err
	}
	if err := store.BlockWorkflowCommentQueue(ctx, task.ID); err != nil {
		return TaskDetail{}, err
	}
	detail, err := s.setTaskStatus(ctx, rootID, task.ID, status, taskEvent, reason, true)
	if err != nil {
		return TaskDetail{}, err
	}
	// 操作员终态不重写 Run 投影，事件按操作员给出的任务终态产生；事件写失败
	// 不回滚已经落库的决定，下一次扫描会补齐。
	s.emitOperatorOutcomeRouterEvent(ctx, store, run.ID, status)
	return detail, nil
}

// projectRunCancelled rewrites the run projection for rows that cancellation
// actually moved. A CAS conflict means a concurrent driver step won; reload and
// reapply rather than silently leaving the projection disagreeing with the rows.
func (s *Service) projectRunCancelled(ctx context.Context, store *TaskStore, runID, reason string) error {
	for attempt := 0; attempt < 5; attempt++ {
		run, err := store.RunflowByID(ctx, runID)
		if err != nil {
			return err
		}
		rows, err := store.ListRunflowNodes(ctx, run.ID)
		if err != nil {
			return err
		}
		if run.NodeStates == nil {
			run.NodeStates = map[string]string{}
		}
		for _, nr := range rows {
			if nr.LoopPath != "" || nr.Status != RunflowNodeCancelled {
				continue
			}
			run.NodeStates[nr.NodeID] = RunflowNodeCancelled
		}
		// 整轮停止也要冻结尚未启动/无行的节点：只改有 cancelled row 的节点会让
		// 投影停在 pending，结算回复和「本轮已结束」判断都看不到取消。已有终态
		// 节点（success/fail/skipped/cancelled）保持原样。
		for _, node := range run.Graph.Nodes {
			if !workflowNodeStateTerminal(run.NodeStates[node.ID]) {
				run.NodeStates[node.ID] = RunflowNodeCancelled
			}
		}
		err = store.SaveRunflowWithEvent(ctx, run, RunflowEvent{
			Type: WorkflowEventRunCancelled, Payload: map[string]any{"reason": strings.TrimSpace(reason)},
		})
		if errors.Is(err, ErrRunConflict) {
			continue
		}
		return err
	}
	return ErrRunConflict
}

// CreateWorkflowNodeAttempt is the explicit retry verb (D9: only with evidence).
// It creates attempt+1 linked to the failed original and never mutates the
// original row, its output, or a comment's frozen binding.
func (s *Service) CreateWorkflowNodeAttempt(ctx context.Context, rootID, taskID, runflowNodeID, reason string) (RunflowNode, error) {
	return s.createWorkflowNodeAttempt(ctx, rootID, taskID, runflowNodeID, reason, "")
}

// createWorkflowNodeAttempt 是显式重试的唯一实现；notBefore 非空时新行一建好就带
// 配额挂起，driver 醒来也只会跳过它，等 coordinate 到点唤醒。
func (s *Service) createWorkflowNodeAttempt(ctx context.Context, rootID, taskID, runflowNodeID, reason, notBefore string) (RunflowNode, error) {
	return s.createWorkflowNodeAttemptWithSession(ctx, rootID, taskID, runflowNodeID, reason, notBefore, "", "", "")
}

func (s *Service) createWorkflowNodeAttemptWithSession(ctx context.Context, rootID, taskID, runflowNodeID, reason, notBefore, sessionMode, requestedSessionKey string, expectedStatus string) (RunflowNode, error) {
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return RunflowNode{}, err
	}
	// 显式重试是用户对失败/未知证据的处理动作，可以重开一个已进入 fail/cancelled
	// 的终态任务；可重试性由原 RunflowNode 的状态决定，而不是任务当前的终态。
	run, found, err := s.runflowForTask(ctx, store, task.ID)
	if err != nil {
		return RunflowNode{}, err
	}
	if !found {
		return RunflowNode{}, fmt.Errorf("%w: task has no workflow run", ErrRunflowNodeNotActionable)
	}
	original, err := store.RunflowNodeByID(ctx, strings.TrimSpace(runflowNodeID))
	if err != nil {
		return RunflowNode{}, err
	}
	if original.RunID != run.ID || original.LoopPath != "" {
		return RunflowNode{}, fmt.Errorf("%w: only a top-level node of this run can be retried", ErrRunflowNodeNotActionable)
	}
	// 可重试性由原 RunflowNode 的状态决定，而不是任务当前的终态。Cancelled 也在内：
	// 进程重启时未知节点之外的节点会被投影成 cancelled，用户明确要求继续时它们
	// 必须能重新排上（否则「让这一轮跑完」永远只能逐个新开）。
	if expectedStatus == RunflowNodeSkipped || expectedStatus == RunflowNodePending {
		if original.Status != expectedStatus {
			return RunflowNode{}, ErrRunflowNodeNotActionable
		}
		if err := checkNodeResumePath(run, original.NodeID); err != nil {
			return RunflowNode{}, err
		}
	} else if expectedStatus == RunflowNodeSuccess {
		node, ok := workflowNodeByID(run.Graph, original.NodeID)
		if !ok || node.Kind != NodeKindAgent || original.Status != RunflowNodeSuccess {
			return RunflowNode{}, fmt.Errorf("%w: only completed agent nodes can reopen", ErrRunflowNodeNotActionable)
		}
	} else {
		switch original.Status {
		case RunflowNodeFail, RunflowNodeUnknown, RunflowNodeWaitingUser, RunflowNodeCancelled:
		default:
			return RunflowNode{}, fmt.Errorf("%w: node run %s is %s", ErrRunflowNodeNotActionable, original.ID, original.Status)
		}
	}
	sessionMode = strings.TrimSpace(sessionMode)
	if sessionMode == "" {
		sessionMode = RouterSessionModeNew
		if strings.TrimSpace(original.SessionKey) != "" {
			sessionMode = RouterSessionModeContinue
		}
	}
	if sessionMode != RouterSessionModeNew && sessionMode != RouterSessionModeContinue {
		return RunflowNode{}, fmt.Errorf("%w: invalid session mode %q", ErrRunflowNodeNotActionable, sessionMode)
	}
	requestedSessionKey = strings.TrimSpace(requestedSessionKey)
	if requestedSessionKey != "" && sessionMode != RouterSessionModeContinue {
		return RunflowNode{}, fmt.Errorf("%w: session_key requires session_mode=continue", ErrRunflowNodeNotActionable)
	}
	targetSessionKey := ""
	if sessionMode == RouterSessionModeContinue {
		targetSessionKey = requestedSessionKey
		if targetSessionKey == "" {
			targetSessionKey = strings.TrimSpace(original.SessionKey)
		}
		if targetSessionKey == "" {
			return RunflowNode{}, fmt.Errorf("%w: node %s has no session to continue", ErrRunflowNodeNotActionable, original.NodeID)
		}
		belongs, err := store.WorkflowNodeHasSession(ctx, run.ID, original.NodeID, targetSessionKey)
		if err != nil {
			return RunflowNode{}, err
		}
		if !belongs {
			return RunflowNode{}, fmt.Errorf("%w: session %s is not a session of node %s", ErrRunflowNodeNotActionable, targetSessionKey, original.NodeID)
		}
	}
	// Starting another attempt while an existing or selected session is still replying
	// can create two writers for one worktree. Active sessions receive messages through
	// send_to_node; they need to settle before a new attempt starts.
	for _, sessionKey := range []string{original.SessionKey, targetSessionKey} {
		if sessionKey != "" && s.sessionRunning(sessionKey) {
			return RunflowNode{}, fmt.Errorf("%w: node %s session %s is still replying; send to it or wait for it to settle", ErrRunflowNodeNotActionable, original.NodeID, sessionKey)
		}
	}
	open, err := store.ListOpenRunflowNodes(ctx, run.ID)
	if err != nil {
		return RunflowNode{}, err
	}
	for _, nr := range open {
		if nr.NodeID == original.NodeID && nr.LoopPath == original.LoopPath {
			return RunflowNode{}, fmt.Errorf("%w: node %s already has an open attempt", ErrRunflowNodeNotActionable, original.NodeID)
		}
	}
	// 配额挂起记账。挂起本身不改变任务状态（到点自己继续），但同一轮里反复等额度
	// 不能无人过问：额度用完说明这件事已经需要人介入，才转 waiting_user 且不建
	// attempt。记账在「已确认这次重试合法」之后，所以一次被拒绝的重试不会白占额度。
	if notBefore != "" {
		granted, used, err := store.IncrementRunflowHolds(ctx, run.ID, supervisionMaxHoldsPerRun)
		if err != nil {
			return RunflowNode{}, err
		}
		if !granted {
			s.noteQuotaHold(ctx, store, task, quotaHoldNoticeID("exhausted:"+run.ID),
				quotaHoldsExhaustedBody(supervisionMaxHoldsPerRun), "", ActivitySeverityError, ActivityClassNeedsYou)
			if _, parkErr := s.setTaskStatus(ctx, rootID, task.ID, StatusWaitingUser,
				"quota_holds_exhausted", quotaHoldsExhaustedBody(supervisionMaxHoldsPerRun), false); parkErr != nil {
				// 额度用完本身是确定的事实，重试它也不会变；但「已经把人叫来」
				// 这件事没做成，必须和额度一起报出去，否则任务看起来像停住了。
				return RunflowNode{}, fmt.Errorf("%w: run %s used %d/%d (parking the task failed: %v)",
					ErrQuotaHoldsExhausted, run.ID, used, supervisionMaxHoldsPerRun, parkErr)
			}
			return RunflowNode{}, fmt.Errorf("%w: run %s used %d/%d", ErrQuotaHoldsExhausted, run.ID, used, supervisionMaxHoldsPerRun)
		}
		s.noteQuotaHold(ctx, store, task, quotaHoldNoticeID(original.ID),
			quotaHoldNoticeBody(original.NodeID, notBefore, used, supervisionMaxHoldsPerRun), "", ActivitySeverityInfo, ActivityClassDiagnostic)
	}
	original.Input = cloneWorkflowOutput(original.Input)
	if original.Input == nil {
		original.Input = map[string]any{}
	}
	delete(original.Input, "prev_attempt_progress")
	if progress := s.prevAttemptProgress(ctx, task.RootID, original); progress != "" {
		original.Input["prev_attempt_progress"] = progress
	}
	original.NotBefore = notBefore
	retried, created, err := store.createRetryRunflowNodeWithSessionMode(ctx, run, original, sessionMode, targetSessionKey)
	if err != nil {
		return RunflowNode{}, err
	}
	if !created {
		// 并发重试已经建好同一个 (node, attempt+1)：同一 attempt 正在排队/在跑，
		// 这是幂等结果，不重复记账、不重复唤醒。
		if retried.Status == RunflowNodeQueued || retried.Status == RunflowNodeRunning {
			return retried, nil
		}
		// 既有行已是终态：说明调用方拿的是非最新 attempt，重试一个早已跑过的
		// 尝试不会产生新回合，不能假装成功。
		return RunflowNode{}, fmt.Errorf("%w: attempt %d of node %s already exists as %s",
			ErrRunflowNodeNotActionable, retried.Attempt, retried.NodeID, retried.Status)
	}
	if _, err := store.AppendRunflowEvent(ctx, RunflowEvent{
		RunID: run.ID, Type: WorkflowEventNodeRetried, NodeID: original.NodeID, RunflowNodeID: retried.ID,
		Attempt: retried.Attempt, Payload: map[string]any{"execution_gen": retried.ExecutionGen, "reason": strings.TrimSpace(reason), "session_mode": sessionMode},
	}); err != nil {
		return RunflowNode{}, err
	}
	if err := store.UpdateTaskStatus(ctx, task.ID, StatusRunning, false); err != nil {
		return RunflowNode{}, err
	}
	_ = store.AddEvent(ctx, TaskEvent{
		ID: newID("event"), TaskID: task.ID, Type: "workflow_node_retried",
		Payload:   eventPayload(map[string]any{"graph_node_id": original.NodeID, "node_id": retried.ID, "execution_gen": retried.ExecutionGen, "reason": strings.TrimSpace(reason), "session_mode": sessionMode}),
		CreatedAt: time.Now().UTC(),
	})
	if err := s.WakeRunflow(ctx, rootID, task.ID, "retry"); err != nil {
		return RunflowNode{}, err
	}
	return retried, nil
}
