package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

func (s *Service) stopScopeRunForTask(ctx context.Context, store *TaskStore, taskID, runID string) (*Runflow, error) {
	if strings.TrimSpace(runID) != "" {
		run, err := store.RunflowByID(ctx, strings.TrimSpace(runID))
		if err != nil {
			return nil, err
		}
		if run.TaskID != taskID {
			return nil, fmt.Errorf("%w: run does not belong to task", ErrStopScopeInvalid)
		}
		return run, nil
	}
	run, found, err := s.runflowForTask(ctx, store, taskID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return run, nil
}

func (s *Service) resolveStopScopeNode(ctx context.Context, store *TaskStore, taskID, runID, nodeRef string) (*Runflow, RunflowNode, error) {
	nodeRef = strings.TrimSpace(nodeRef)
	if nodeRef == "" {
		return nil, RunflowNode{}, fmt.Errorf("%w: runflow node id required", ErrStopScopeInvalid)
	}
	run, err := s.stopScopeRunForTask(ctx, store, taskID, runID)
	if err != nil {
		return nil, RunflowNode{}, err
	}
	if nr, err := store.RunflowNodeByID(ctx, nodeRef); err == nil {
		if run == nil || nr.RunID == run.ID {
			if run == nil {
				run, err = s.stopScopeRunForTask(ctx, store, taskID, nr.RunID)
				if err != nil {
					return nil, RunflowNode{}, err
				}
			}
			return run, nr, nil
		}
	}
	if run != nil {
		rows, err := store.ListRunflowNodes(ctx, run.ID)
		if err != nil {
			return nil, RunflowNode{}, err
		}
		for _, nr := range rows {
			if nr.ID == nodeRef || nr.NodeID == nodeRef {
				return run, nr, nil
			}
		}
	}
	return nil, RunflowNode{}, fmt.Errorf("%w: runflow node %s not found", ErrStopScopeNotFound, nodeRef)
}

func mergeStopScopeResults(dst *StopScopeResult, src StopScopeResult) {
	dst.RevokedInbox += src.RevokedInbox
	dst.CancelledWaits += src.CancelledWaits
	dst.BlockedComments += src.BlockedComments
	dst.BlockedMessages += src.BlockedMessages
	dst.WorkerRevocations = append(dst.WorkerRevocations, src.WorkerRevocations...)
	dst.InFlightFacts = append(dst.InFlightFacts, src.InFlightFacts...)
	dst.Facts = append(dst.Facts, src.Facts...)
	for _, r := range src.UnconfirmedResources {
		addUnconfirmedResource(dst, r)
	}
}

func appendInFlightFact(res *StopScopeResult, fact StopScopeInFlightFact, openResource bool) {
	res.InFlightFacts = append(res.InFlightFacts, fact)
	if !fact.Confirmed && openResource {
		addUnconfirmedResource(res, "in_flight:"+fact.RunflowNodeID)
	}
}

func (s *Service) stopScopeCancelTimeout() time.Duration {
	if s != nil && s.workflowCancelTimeout > 0 {
		return s.workflowCancelTimeout
	}
	return 10 * time.Second
}

func (s *Service) interruptForStopScope(ctx context.Context, rootID string, nr RunflowNode) (bool, string) {
	if strings.TrimSpace(nr.SessionKey) == "" {
		return false, "node has no session to interrupt"
	}
	canceller := s.workflowCancellerFor(rootID)
	if canceller == nil {
		return false, "workflow canceller unavailable"
	}
	cctx, cancel := context.WithTimeout(ctx, s.stopScopeCancelTimeout())
	defer cancel()
	if err := canceller.CancelWorkflowNode(cctx, nr); err != nil {
		return false, "interrupt failed: " + err.Error()
	}
	return true, "interrupt dispatched"
}

func (s *Service) applyInterruptScope(ctx context.Context, store *TaskStore, task Task, req StopScopeRequest, res *StopScopeResult) error {
	if isTerminalStatus(task.Status) {
		return fmt.Errorf("%w: task is %s", ErrRunflowNodeNotActionable, task.Status)
	}
	run, err := s.stopScopeRunForTask(ctx, store, task.ID, req.RunID)
	if err != nil {
		return err
	}
	var targets []RunflowNode
	if req.RunflowNodeID != "" {
		run, nr, err := s.resolveStopScopeNode(ctx, store, task.ID, req.RunID, req.RunflowNodeID)
		if err != nil {
			return err
		}
		res.Scope.RunID, res.Scope.RunflowNodeID, res.Scope.SessionKey = run.ID, nr.ID, nr.SessionKey
		if nr.Status != RunflowNodeRunning {
			return fmt.Errorf("%w: node %s is %s; only a running node has a live turn to interrupt", ErrRunflowNodeNotActionable, nr.NodeID, nr.Status)
		}
		targets = append(targets, nr)
	} else if run != nil {
		rows, err := store.ListOpenRunflowNodes(ctx, run.ID)
		if err != nil {
			return err
		}
		for _, nr := range rows {
			if nr.Status == RunflowNodeRunning {
				targets = append(targets, nr)
			}
		}
	}
	if err := writeStopScope(ctx, store.db, res.Scope); err != nil {
		return err
	}
	anyConfirmed := false
	for _, nr := range targets {
		ok, fact := s.interruptForStopScope(ctx, req.RootID, nr)
		current, rerr := store.RunflowNodeByID(ctx, nr.ID)
		after := nr.Status
		if rerr == nil {
			after = current.Status
		}
		appendInFlightFact(res, StopScopeInFlightFact{
			RunflowNodeID: nr.ID, NodeID: nr.NodeID, Action: "interrupt",
			BeforeStatus: nr.Status, AfterStatus: after, Confirmed: ok, Fact: fact,
		}, true)
		if ok {
			anyConfirmed = true
			res.Facts = append(res.Facts, fmt.Sprintf("interrupted node %s", nr.ID))
		}
	}
	if anyConfirmed {
		_ = store.AddEvent(ctx, TaskEvent{
			ID: newID("event"), TaskID: task.ID, Type: "node_interrupted_by_router",
			Payload: eventPayload(map[string]any{
				"scope_id": res.Scope.ScopeID, "reason": req.Reason,
				"node_run_ids": func() []string {
					var ids []string
					for _, f := range res.InFlightFacts {
						if f.Confirmed {
							ids = append(ids, f.RunflowNodeID)
						}
					}
					return ids
				}(),
			}),
			CreatedAt: time.Now().UTC(),
		})
		s.broadcastTask(ctx, store, task.ID)
	}
	return nil
}

func (s *Service) applyCancelNodeScope(ctx context.Context, store *TaskStore, task Task, req StopScopeRequest, res *StopScopeResult) error {
	if isTerminalStatus(task.Status) {
		return fmt.Errorf("%w: task is %s", ErrRunflowNodeNotActionable, task.Status)
	}
	run, nr, err := s.resolveStopScopeNode(ctx, store, task.ID, req.RunID, req.RunflowNodeID)
	if err != nil {
		return err
	}
	switch nr.Status {
	case RunflowNodeSuccess, RunflowNodeFail, RunflowNodeCancelled, RunflowNodeSkipped:
		res.Scope.RunID, res.Scope.RunflowNodeID, res.Scope.SessionKey, res.Scope.ExecutionGen = run.ID, nr.ID, nr.SessionKey, nr.ExecutionGen
		return writeStopScope(ctx, store.db, res.Scope)
	case RunflowNodePending:
		if workflowNodeAwaitingUser(nr.PendingReason) {
			return fmt.Errorf("%w: node %s is waiting for the user", ErrRunflowNodeNotActionable, nr.NodeID)
		}
	}
	execGen := nr.ExecutionGen
	if req.ExecutionGen > 0 {
		execGen = req.ExecutionGen
	}
	res.Scope.RunID, res.Scope.RunflowNodeID = run.ID, nr.ID
	res.Scope.SessionKey, res.Scope.ExecutionGen = nr.SessionKey, execGen
	req.RunID, req.RunflowNodeID, req.SessionKey = run.ID, nr.ID, nr.SessionKey
	unlockSeal := s.lockWorkflowNodeFinish(nr.ID)
	err = writeStopScope(ctx, store.db, res.Scope)
	unlockSeal()
	if err != nil {
		return err
	}
	filter := stopScopeRevokeFilter{sessionKey: nr.SessionKey, runID: run.ID, nodeRunID: nr.ID, nodeID: nr.NodeID}
	if err := s.revokeStopScopeDeliveries(ctx, store, req, res, filter); err != nil {
		return err
	}
	if err := s.stopExternalJobsForTask(ctx, store, req, res, nr.ID, nr.NodeID); err != nil {
		return err
	}
	wasRunning := nr.Status == RunflowNodeRunning
	interruptOK, interruptFact := true, ""
	if wasRunning {
		interruptOK, interruptFact = s.interruptForStopScope(ctx, req.RootID, nr)
	}
	unlock := s.lockWorkflowNodeFinish(nr.ID)
	changed, cerr := s.cancelRunflowNodeProjected(ctx, store, run, nr, req.Reason)
	unlock()
	if cerr != nil {
		return cerr
	}
	if changed {
		s.terminateRunflowNodes(ctx, req.RootID, store, run.ID, []RunflowNode{nr})
		_ = store.AddEvent(ctx, TaskEvent{
			ID: newID("event"), TaskID: task.ID, Type: "node_cancelled_by_router",
			Payload: eventPayload(map[string]any{
				"node_id": nr.NodeID, "node_run_id": nr.ID, "scope_id": res.Scope.ScopeID,
				"reason": strings.TrimSpace(req.Reason),
			}), CreatedAt: time.Now().UTC(),
		})
		if err := s.WakeRunflow(ctx, req.RootID, task.ID, "router_cancel_node"); err != nil {
			return err
		}
	}
	current, rerr := store.RunflowNodeByID(ctx, nr.ID)
	after := nr.Status
	if rerr == nil {
		after = current.Status
	}
	fact := StopScopeInFlightFact{
		RunflowNodeID: nr.ID, NodeID: nr.NodeID, Action: "cancel_node",
		BeforeStatus: nr.Status, AfterStatus: after,
		Confirmed: after == RunflowNodeCancelled || after == RunflowNodeSuccess || after == RunflowNodeFail || after == RunflowNodeSkipped,
		Fact:      interruptFact,
	}
	if wasRunning && !interruptOK && strings.HasPrefix(interruptFact, "interrupt failed:") {
		fact.Confirmed = false
	}
	if fact.Fact == "" {
		fact.Fact = "node cancelled"
	}
	appendInFlightFact(res, fact, true)
	s.broadcastTask(ctx, store, task.ID)
	return nil
}

func (s *Service) applyStopRunScope(ctx context.Context, store *TaskStore, task Task, req StopScopeRequest, res *StopScopeResult) error {
	if isTerminalStatus(task.Status) {
		return fmt.Errorf("%w: task is %s", ErrRunflowNodeNotActionable, task.Status)
	}
	run, err := s.stopScopeRunForTask(ctx, store, task.ID, req.RunID)
	if err != nil {
		return err
	}
	var before []RunflowNode
	if run != nil {
		res.Scope.RunID = run.ID
		req.RunID = run.ID
		if err := writeStopScope(ctx, store.db, res.Scope); err != nil {
			return err
		}
		before, _ = store.ListCancellableRunflowNodes(ctx, run.ID)
	}
	if err := s.revokeStopScopeDeliveries(ctx, store, req, res, stopScopeRevokeFilter{all: true}); err != nil {
		return err
	}
	if err := s.stopExternalJobsForTask(ctx, store, req, res, "", ""); err != nil {
		return err
	}
	if run != nil {
		if err := s.cancelOpenRunflowNodes(ctx, req.RootID, store, run.ID, req.Reason); err != nil {
			return err
		}
		s.stopWorkflowDriver(req.RootID, task.ID)
		if err := s.cancelOpenRunflowNodes(ctx, req.RootID, store, run.ID, req.Reason); err != nil {
			return err
		}
		if err := s.projectRunCancelled(ctx, store, run.ID, req.Reason); err != nil {
			return err
		}
	}
	if _, err := s.setTaskStatus(ctx, req.RootID, task.ID, StatusPending, "task_paused", req.Reason, false); err != nil {
		return err
	}
	if run != nil {
		if fresh, ok, err := s.runflowForTask(ctx, store, task.ID); err == nil && ok {
			run = fresh
		}
		s.settleWorkflowReply(ctx, store, run)
	}
	for _, nr := range before {
		current, rerr := store.RunflowNodeByID(ctx, nr.ID)
		after := nr.Status
		if rerr == nil {
			after = current.Status
		}
		fact := StopScopeInFlightFact{
			RunflowNodeID: nr.ID, NodeID: nr.NodeID, Action: "stop_run",
			BeforeStatus: nr.Status, AfterStatus: after,
			Confirmed: after == RunflowNodeCancelled || after == RunflowNodeSuccess || after == RunflowNodeFail || after == RunflowNodeSkipped,
			Fact:      "run stopped",
		}
		if !fact.Confirmed {
			fact.Fact = "node still open after stop"
		}
		appendInFlightFact(res, fact, true)
	}
	_ = store.BlockWorkflowCommentQueue(ctx, task.ID)
	s.broadcastTask(ctx, store, task.ID)
	return nil
}

func (s *Service) applyCancelTaskScope(ctx context.Context, store *TaskStore, task Task, req StopScopeRequest, res *StopScopeResult) error {
	run, err := s.stopScopeRunForTask(ctx, store, task.ID, req.RunID)
	if err != nil {
		return err
	}
	var before []RunflowNode
	if run != nil {
		res.Scope.RunID = run.ID
		req.RunID = run.ID
		if err := writeStopScope(ctx, store.db, res.Scope); err != nil {
			return err
		}
		before, _ = store.ListCancellableRunflowNodes(ctx, run.ID)
	}
	// 先写终态封板，再撤销未发起动作/等待/投递与 Worker 身份。
	_, termRes, err := s.sealAndRevokeTerminal(ctx, store, task, StatusCancelled, req.Reason)
	if err != nil {
		return err
	}
	mergeStopScopeResults(res, termRes)
	if run != nil {
		if err := s.cancelOpenRunflowNodes(ctx, req.RootID, store, run.ID, req.Reason); err != nil {
			return err
		}
		s.stopWorkflowDriver(req.RootID, task.ID)
		if err := s.cancelOpenRunflowNodes(ctx, req.RootID, store, run.ID, req.Reason); err != nil {
			return err
		}
		if err := s.projectRunCancelled(ctx, store, run.ID, req.Reason); err != nil {
			return err
		}
	}
	if _, err := s.setTaskStatusWithSeal(ctx, req.RootID, task.ID, StatusCancelled, "cancelled", req.Reason, true, &termRes); err != nil {
		return err
	}
	if err := s.confirmStopScopeResult(ctx, store, termRes); err != nil {
		return err
	}
	if run != nil {
		if fresh, ok, err := s.runflowForTask(ctx, store, task.ID); err == nil && ok {
			run = fresh
		}
		s.settleWorkflowReply(ctx, store, run)
	}
	for _, nr := range before {
		current, rerr := store.RunflowNodeByID(ctx, nr.ID)
		after := nr.Status
		if rerr == nil {
			after = current.Status
		}
		fact := StopScopeInFlightFact{
			RunflowNodeID: nr.ID, NodeID: nr.NodeID, Action: "cancel_task",
			BeforeStatus: nr.Status, AfterStatus: after,
			Confirmed: after == RunflowNodeCancelled || after == RunflowNodeSuccess || after == RunflowNodeFail || after == RunflowNodeSkipped,
			Fact:      "task cancelled",
		}
		if !fact.Confirmed {
			fact.Fact = "node still open after cancel"
			if errors.Is(rerr, ErrRunflowNodeNotFound) {
				fact.Confirmed = true
			}
		}
		appendInFlightFact(res, fact, true)
	}
	_ = store.BlockWorkflowCommentQueue(ctx, task.ID)
	s.broadcastTask(ctx, store, task.ID)
	return nil
}

// enforceStopScopeForAttemptLocked 用于已持有节点收尾锁的路径（独立树 merge
// 两侧与落终态前），不再重复取锁。
func (s *Service) enforceStopScopeForAttemptLocked(ctx context.Context, store *TaskStore, run *Runflow, nr RunflowNode) (RunflowNode, error) {
	blocked, why, err := s.stopScopeBlocksAttempt(ctx, store, run, nr)
	if err != nil {
		return nr, err
	}
	if !blocked {
		return nr, nil
	}
	actx := context.WithoutCancel(ctx)
	changed, cerr := store.CancelRunflowNode(actx, nr, "stop scope: "+why)
	if cerr != nil {
		return nr, fmt.Errorf("%w: %s (%v)", ErrStopScopeSealed, why, cerr)
	}
	if changed {
		_, _ = NewPendingAskStore(store.db).EndOpenWorkflowQuestionAsksForRunflowNode(actx, nr.ID, "stop scope: "+why)
	}
	current, rerr := store.RunflowNodeByID(actx, nr.ID)
	if rerr != nil {
		return nr, fmt.Errorf("%w: %s", ErrStopScopeSealed, why)
	}
	return current, fmt.Errorf("%w: %s", ErrStopScopeSealed, why)
}
