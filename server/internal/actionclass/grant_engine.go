package actionclass

import (
	"context"
	"fmt"
	"strings"
)

// Prepare 由目标端登记准备记录并锁住实际资源。取消标记与资源锁都在同一临界区内。
func (e *GrantEngine) Prepare(ctx context.Context, req GrantRequest) (GrantRecord, error) {
	if err := ctx.Err(); err != nil {
		return GrantRecord{}, err
	}
	if strings.TrimSpace(req.ActionID) == "" || strings.TrimSpace(req.TaskID) == "" ||
		strings.TrimSpace(req.TargetNode) == "" || strings.TrimSpace(req.ExecutionInstance) == "" ||
		strings.TrimSpace(req.ConnectionID) == "" {
		return GrantRecord{}, ErrGrantInvalidPermit
	}
	e.mu.Lock()
	if e.stopped[req.TaskID] {
		rec := GrantRecord{
			ActionID: req.ActionID, TaskID: req.TaskID, ProjectID: req.ProjectID,
			TargetNode: req.TargetNode, RootID: req.RootID, RootInstance: req.RootInstance,
			Resource: req.Resource, State: GrantCancelled, StopRequested: true,
			Reason: "task already stopped", UpdatedAt: e.now(),
			StopReceipt: &StopReceipt{ActionID: req.ActionID, TaskID: req.TaskID,
				TargetNode: req.TargetNode, Resource: req.Resource, Reason: "task already stopped",
				Confirmed: true, At: e.now()},
		}
		e.mu.Unlock()
		return rec, ErrGrantCancelled
	}
	if existing, ok := e.records[req.ActionID]; ok {
		e.mu.Unlock()
		return cloneGrantRecord(existing), ErrGrantReplay
	}
	if req.Resource != "" {
		if holder, busy := e.locks[req.Resource]; busy && holder != req.ActionID {
			e.mu.Unlock()
			return GrantRecord{}, ErrGrantResourceBusy
		}
	}
	rec := &GrantRecord{
		ActionID: req.ActionID, TaskID: req.TaskID, ProjectID: req.ProjectID,
		TargetNode: req.TargetNode, RootID: req.RootID, RootInstance: req.RootInstance,
		Revision: req.Revision, Action: req.Action,
		Resource: req.Resource, ParamsDigest: req.ParamsDigest,
		ConnectionID: req.ConnectionID, ExecutionInstance: req.ExecutionInstance,
		MandateGeneration: req.MandateGeneration, DecisionVersion: req.DecisionVersion,
		RequiresApproval: req.RequiresApproval,
		ActorID:          req.ActorID, ActorRole: req.ActorRole, SessionKey: req.SessionKey,
		MandateTaskID: req.MandateTaskID, Scopes: append([]string(nil), req.Scopes...),
		State: GrantPrepared, UpdatedAt: e.now(),
	}
	e.records[req.ActionID] = rec
	if req.Resource != "" {
		e.locks[req.Resource] = req.ActionID
	}
	if err := e.persistLocked(); err != nil {
		delete(e.records, req.ActionID)
		if req.Resource != "" && e.locks[req.Resource] == req.ActionID {
			delete(e.locks, req.Resource)
		}
		e.mu.Unlock()
		return GrantRecord{}, err
	}
	hooks := e.hooks
	e.mu.Unlock()

	var hookErr error
	if hooks.AfterPrepare != nil {
		hookErr = hooks.AfterPrepare(req.ActionID)
	}
	e.mu.Lock()
	current := cloneGrantRecord(e.records[req.ActionID])
	e.mu.Unlock()
	return current, hookErr
}

// CommitGrant 是控制端的独立许可事务：比较决定版本、有效委托、禁令与审批后，
// 只签发一次性执行许可。取消先到时必须拒绝。
func (e *GrantEngine) CommitGrant(ctx context.Context, actionID string, decision GrantDecision) (ExecutionPermit, error) {
	if err := ctx.Err(); err != nil {
		return ExecutionPermit{}, err
	}
	e.mu.Lock()
	rec := e.records[actionID]
	if rec == nil {
		e.mu.Unlock()
		return ExecutionPermit{}, ErrGrantNotFound
	}
	if e.stopped[rec.TaskID] || rec.StopRequested || rec.State == GrantCancelled || rec.State == GrantStopped {
		out := permitValue(rec)
		e.mu.Unlock()
		return out, ErrGrantCancelled
	}
	switch rec.State {
	case GrantPrepared:
	case GrantGranted:
		out := permitValue(rec)
		e.mu.Unlock()
		return out, ErrGrantAlreadyIssued
	case GrantInFlight, GrantUnknown, GrantCompleted:
		out := permitValue(rec)
		e.mu.Unlock()
		return out, ErrGrantAlreadyLaunched
	default:
		out := permitValue(rec)
		e.mu.Unlock()
		return out, ErrGrantReplay
	}
	if decision.DecisionVersion != rec.DecisionVersion || decision.MandateGeneration != rec.MandateGeneration {
		e.mu.Unlock()
		return ExecutionPermit{}, ErrGrantStaleVersion
	}
	if !decision.MandateValid {
		e.mu.Unlock()
		return ExecutionPermit{}, ErrGrantMandate
	}
	if decision.Prohibited {
		e.mu.Unlock()
		return ExecutionPermit{}, ErrGrantProhibited
	}
	if rec.RequiresApproval && !decision.ApprovalValid {
		e.mu.Unlock()
		return ExecutionPermit{}, ErrGrantApproval
	}
	if rec.TargetNode == "" || rec.ExecutionInstance == "" || rec.ConnectionID == "" {
		e.mu.Unlock()
		return ExecutionPermit{}, ErrGrantInvalidPermit
	}
	if (decision.TargetNode != "" && decision.TargetNode != rec.TargetNode) ||
		(decision.ExecutionInstance != "" && decision.ExecutionInstance != rec.ExecutionInstance) ||
		(decision.ConnectionID != "" && decision.ConnectionID != rec.ConnectionID) {
		e.mu.Unlock()
		return ExecutionPermit{}, ErrGrantConnection
	}
	permit := &ExecutionPermit{
		PermitID: fmt.Sprintf("permit-%s-%d-%d", rec.ActionID, rec.MandateGeneration, rec.DecisionVersion),
		ActionID: rec.ActionID, TargetNode: rec.TargetNode, ExecutionInstance: rec.ExecutionInstance,
		ConnectionID: rec.ConnectionID, MandateGeneration: rec.MandateGeneration,
		DecisionVersion: rec.DecisionVersion, Granted: true,
	}
	rec.Permit = permit
	rec.State = GrantGranted
	rec.UpdatedAt = e.now()
	if err := e.persistLocked(); err != nil {
		rec.Permit = nil
		rec.State = GrantPrepared
		e.mu.Unlock()
		return ExecutionPermit{}, err
	}
	hooks := e.hooks
	e.mu.Unlock()

	if hooks.AfterGrant != nil {
		if err := hooks.AfterGrant(actionID); err != nil {
			return *permit, err
		}
	}
	e.mu.Lock()
	current := e.records[actionID]
	out := permitValue(current)
	state := current.State
	e.mu.Unlock()
	if state != GrantGranted || out.Revoked || !out.Granted {
		return out, ErrGrantCancelled
	}
	return out, nil
}

func permitValue(rec *GrantRecord) ExecutionPermit {
	if rec == nil || rec.Permit == nil {
		return ExecutionPermit{}
	}
	return *rec.Permit
}

// Cancel 与 CommitGrant 在同一 task 上按序生效。未启动的许可立刻失效并释放资源；
// 已进入在途的执行只标记停止请求，必须由目标端确认回执，不能声称已撤回。
func (e *GrantEngine) Cancel(_ context.Context, taskID, actionID, reason string) (GrantRecord, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if strings.TrimSpace(taskID) != "" {
		e.stopped[taskID] = true
	}
	rec := e.records[actionID]
	if rec == nil && strings.TrimSpace(actionID) == "" && strings.TrimSpace(taskID) != "" {
		for _, candidate := range e.records {
			if candidate.TaskID != taskID {
				continue
			}
			if rec == nil || candidate.UpdatedAt.After(rec.UpdatedAt) {
				rec = candidate
			}
		}
	}
	if rec == nil {
		_ = e.persistLocked()
		return GrantRecord{
			TaskID: taskID, State: GrantCancelled, StopRequested: true, Reason: reason,
			UpdatedAt:   e.now(),
			StopReceipt: &StopReceipt{TaskID: taskID, Reason: reason, Confirmed: true, At: e.now()},
		}, nil
	}
	if taskID == "" {
		e.stopped[rec.TaskID] = true
	}
	e.markStopLocked(rec, reason)
	rec.UpdatedAt = e.now()
	if err := e.persistLocked(); err != nil {
		return cloneGrantRecord(rec), err
	}
	return cloneGrantRecord(rec), nil
}

func (e *GrantEngine) markStopLocked(rec *GrantRecord, reason string) {
	rec.StopRequested = true
	if rec.Reason == "" {
		rec.Reason = reason
	}
	switch rec.State {
	case GrantPrepared, GrantGranted:
		rec.State = GrantCancelled
		if rec.Permit != nil {
			rec.Permit.Revoked = true
			rec.Permit.Granted = false
		}
		rec.StopReceipt = &StopReceipt{
			ActionID: rec.ActionID, TaskID: rec.TaskID, TargetNode: rec.TargetNode,
			Resource: rec.Resource, Reason: reason, Confirmed: true, At: e.now(),
		}
		e.releaseLockLocked(rec)
	case GrantInFlight, GrantUnknown:
		// 在途/未知：只记停止请求，等待目标端回执。
	case GrantCancelled, GrantStopped:
		if rec.StopReceipt == nil {
			rec.StopReceipt = &StopReceipt{
				ActionID: rec.ActionID, TaskID: rec.TaskID, TargetNode: rec.TargetNode,
				Resource: rec.Resource, Reason: reason, Confirmed: true, At: e.now(),
			}
		}
	}
}

func (e *GrantEngine) releaseLockLocked(rec *GrantRecord) {
	if rec.Resource != "" && e.locks[rec.Resource] == rec.ActionID {
		delete(e.locks, rec.Resource)
	}
}

// Disconnect 让绑定到该连接的许可永久失效；已启动的进入未知等待核对，绝不重放。
func (e *GrantEngine) Disconnect(_ context.Context, connectionID string) ([]GrantRecord, error) {
	connectionID = strings.TrimSpace(connectionID)
	if connectionID == "" {
		return nil, nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var changed []GrantRecord
	for _, rec := range e.records {
		if rec.ConnectionID != connectionID {
			continue
		}
		if rec.Permit != nil {
			rec.Permit.Revoked = true
			rec.Permit.Granted = false
		}
		switch rec.State {
		case GrantPrepared, GrantGranted:
			rec.State = GrantCancelled
			rec.StopRequested = true
			rec.Reason = "connection disconnected"
			rec.StopReceipt = &StopReceipt{
				ActionID: rec.ActionID, TaskID: rec.TaskID, TargetNode: rec.TargetNode,
				Resource: rec.Resource, Reason: "connection disconnected", Confirmed: true, At: e.now(),
			}
			e.releaseLockLocked(rec)
		case GrantInFlight:
			rec.State = GrantUnknown
			rec.StopRequested = true
			rec.Reason = "connection disconnected while in flight"
		case GrantUnknown:
			rec.StopRequested = true
		default:
			continue
		}
		rec.UpdatedAt = e.now()
		changed = append(changed, cloneGrantRecord(rec))
	}
	if len(changed) > 0 {
		if err := e.persistLocked(); err != nil {
			return changed, err
		}
	}
	return changed, nil
}

// Recover 在进程重启后收回所有旧许可：未启动的准备/许可作废；已尝试启动的
// 转入 unknown 等待核对，记录启动次数，绝不自动或重放二次启动。
func (e *GrantEngine) Recover(_ context.Context) ([]GrantRecord, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var changed []GrantRecord
	for _, rec := range e.records {
		if rec.Permit != nil {
			rec.Permit.Revoked = true
			rec.Permit.Granted = false
		}
		switch rec.State {
		case GrantPrepared:
			rec.State = GrantCancelled
			rec.StopRequested = true
			rec.Reason = "recovered before grant"
			rec.StopReceipt = &StopReceipt{
				ActionID: rec.ActionID, TaskID: rec.TaskID, TargetNode: rec.TargetNode,
				Resource: rec.Resource, Reason: rec.Reason, Confirmed: true, At: e.now(),
			}
			e.releaseLockLocked(rec)
		case GrantGranted:
			if !rec.LaunchAttempted {
				rec.State = GrantCancelled
				rec.StopRequested = true
				rec.Reason = "recovered before launch"
				rec.StopReceipt = &StopReceipt{
					ActionID: rec.ActionID, TaskID: rec.TaskID, TargetNode: rec.TargetNode,
					Resource: rec.Resource, Reason: rec.Reason, Confirmed: true, At: e.now(),
				}
				e.releaseLockLocked(rec)
			} else {
				rec.State = GrantUnknown
				rec.StopRequested = true
				rec.Reason = "recovered after restart; process creation unknown"
			}
		case GrantInFlight:
			rec.State = GrantUnknown
			rec.StopRequested = true
			rec.Reason = "recovered after restart; reconcile never relaunch"
		case GrantUnknown:
			rec.StopRequested = true
		default:
			continue
		}
		rec.UpdatedAt = e.now()
		changed = append(changed, cloneGrantRecord(rec))
	}
	e.rebuildLocksLocked()
	if err := e.persistLocked(); err != nil {
		return changed, err
	}
	return changed, nil
}

func (e *GrantEngine) MarkStopRequested(_ context.Context, actionID, reason string) (GrantRecord, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	rec := e.records[actionID]
	if rec == nil {
		return GrantRecord{}, ErrGrantNotFound
	}
	switch rec.State {
	case GrantCompleted:
		return cloneGrantRecord(rec), nil
	case GrantCancelled, GrantStopped:
		rec.StopRequested = true
	default:
		if rec.TaskID != "" {
			e.stopped[rec.TaskID] = true
		}
		e.markStopLocked(rec, reason)
	}
	rec.UpdatedAt = e.now()
	if err := e.persistLocked(); err != nil {
		return cloneGrantRecord(rec), err
	}
	return cloneGrantRecord(rec), nil
}

func (e *GrantEngine) AcknowledgeStop(_ context.Context, actionID string, receipt StopReceipt) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	rec := e.records[actionID]
	if rec == nil {
		return ErrGrantNotFound
	}
	if receipt.ActionID == "" {
		receipt.ActionID = actionID
	}
	if receipt.TaskID == "" {
		receipt.TaskID = rec.TaskID
	}
	if receipt.TargetNode == "" {
		receipt.TargetNode = rec.TargetNode
	}
	if receipt.Resource == "" {
		receipt.Resource = rec.Resource
	}
	if receipt.At.IsZero() {
		receipt.At = e.now()
	}
	receipt.Confirmed = true
	cp := receipt
	rec.StopReceipt = &cp
	rec.StopRequested = true
	if rec.State != GrantCancelled {
		rec.State = GrantStopped
	}
	e.releaseLockLocked(rec)
	rec.UpdatedAt = e.now()
	return e.persistLocked()
}

func (e *GrantEngine) beginLaunch(conn TargetConnection, permit ExecutionPermit) (GrantRecord, error) {
	if !conn.Connected || strings.TrimSpace(conn.ID) == "" {
		return GrantRecord{}, ErrGrantConnection
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	rec := e.records[permit.ActionID]
	if rec == nil {
		return GrantRecord{}, ErrGrantNotFound
	}
	if e.stopped[rec.TaskID] || rec.StopRequested || rec.State == GrantCancelled || rec.State == GrantStopped {
		return cloneGrantRecord(rec), ErrGrantCancelled
	}
	if rec.State == GrantInFlight || rec.State == GrantUnknown || rec.State == GrantCompleted || rec.LaunchAttempted {
		if permit.PermitID != "" && rec.Permit != nil && rec.Permit.Revoked {
			return cloneGrantRecord(rec), ErrGrantPermitRevoked
		}
		return cloneGrantRecord(rec), ErrGrantReplay
	}
	if rec.Permit == nil || permit.PermitID == "" || permit.PermitID != rec.Permit.PermitID || !permit.Granted {
		return cloneGrantRecord(rec), ErrGrantInvalidPermit
	}
	if rec.TargetNode == "" || rec.ExecutionInstance == "" || rec.ConnectionID == "" ||
		permit.TargetNode != rec.TargetNode || permit.ExecutionInstance != rec.ExecutionInstance ||
		permit.ConnectionID != rec.ConnectionID || conn.ID != rec.ConnectionID ||
		conn.Instance != rec.ExecutionInstance || conn.TargetNode != rec.TargetNode {
		return cloneGrantRecord(rec), ErrGrantConnection
	}
	if rec.Permit.Revoked || permit.Revoked || !rec.Permit.Granted || !permit.Granted {
		return cloneGrantRecord(rec), ErrGrantPermitRevoked
	}
	if rec.State != GrantGranted {
		return cloneGrantRecord(rec), ErrGrantInvalidPermit
	}
	rec.LaunchAttempted = true
	rec.State = GrantInFlight
	rec.UpdatedAt = e.now()
	if err := e.persistLocked(); err != nil {
		return cloneGrantRecord(rec), err
	}
	return cloneGrantRecord(rec), nil
}

func (e *GrantEngine) failLaunch(actionID string, launchErr error) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	rec := e.records[actionID]
	if rec == nil {
		return ErrGrantNotFound
	}
	rec.State = GrantUnknown
	rec.Reason = "launch failed or unknown: " + launchErr.Error()
	rec.UpdatedAt = e.now()
	return e.persistLocked()
}

func (e *GrantEngine) completeLaunch(actionID string, result LaunchResult) (GrantRecord, GrantHooks, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	rec := e.records[actionID]
	if rec == nil {
		return GrantRecord{}, GrantHooks{}, ErrGrantNotFound
	}
	rec.State = GrantInFlight
	rec.LaunchCount = maxInt(rec.LaunchCount, 1)
	rec.ProcessID = result.ProcessID
	rec.UpdatedAt = e.now()
	hooks := e.hooks
	if err := e.persistLocked(); err != nil {
		return cloneGrantRecord(rec), hooks, err
	}
	return cloneGrantRecord(rec), hooks, nil
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
