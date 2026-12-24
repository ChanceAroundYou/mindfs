package actionclass

import (
	"context"
	"sync"
)

// TargetGate 是目标端的执行闸门：在真正启动进程前复核委托与后果，
// 并把本地 stop/start 串行化。即使控制端已签发许可，目标端停止请求、
// 断线或失联也会阻止启动；已经启动的只能停并回执，绝不第二次启动。
type TargetGate struct {
	mu       sync.Mutex
	engine   *GrantEngine
	launcher Launcher
	recheck  func(context.Context, GrantRecord) error
}

func NewTargetGate(engine *GrantEngine, launcher Launcher) *TargetGate {
	return &TargetGate{engine: engine, launcher: launcher}
}

func (g *TargetGate) SetRecheck(fn func(context.Context, GrantRecord) error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.recheck = fn
}

func (g *TargetGate) Start(ctx context.Context, conn TargetConnection, permit ExecutionPermit) (LaunchResult, error) {
	if err := ctx.Err(); err != nil {
		return LaunchResult{}, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	rec, ok := g.engine.Record(permit.ActionID)
	if !ok {
		return LaunchResult{}, ErrGrantNotFound
	}
	if g.recheck != nil {
		if err := g.recheck(ctx, rec); err != nil {
			return LaunchResult{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return LaunchResult{}, err
	}
	authorized, err := g.engine.beginLaunch(conn, permit)
	if err != nil {
		return LaunchResult{}, err
	}
	req := GrantRequest{
		ActionID: authorized.ActionID, TaskID: authorized.TaskID,
		ProjectID: authorized.ProjectID, TargetNode: authorized.TargetNode,
		RootID: authorized.RootID, RootInstance: authorized.RootInstance,
		Revision: authorized.Revision, Action: authorized.Action,
		Resource: authorized.Resource, ParamsDigest: authorized.ParamsDigest,
		ConnectionID: authorized.ConnectionID, ExecutionInstance: authorized.ExecutionInstance,
		MandateGeneration: authorized.MandateGeneration, DecisionVersion: authorized.DecisionVersion,
		RequiresApproval: authorized.RequiresApproval,
		ActorID:          authorized.ActorID, ActorRole: authorized.ActorRole, SessionKey: authorized.SessionKey,
		MandateTaskID: authorized.MandateTaskID, Scopes: append([]string(nil), authorized.Scopes...),
	}
	result, launchErr := g.launcher.Launch(ctx, permit.ActionID, req)
	if launchErr != nil {
		_ = g.engine.failLaunch(permit.ActionID, launchErr)
		return LaunchResult{}, launchErr
	}
	_, hooks, err := g.engine.completeLaunch(permit.ActionID, result)
	if err != nil {
		return result, err
	}
	if hooks.AfterProcessCreate != nil {
		if err := hooks.AfterProcessCreate(permit.ActionID); err != nil {
			return result, err
		}
	}
	return result, nil
}

func (g *TargetGate) Stop(ctx context.Context, actionID, reason string) (StopReceipt, error) {
	if err := ctx.Err(); err != nil {
		return StopReceipt{}, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	rec, err := g.engine.MarkStopRequested(ctx, actionID, reason)
	if err != nil {
		return StopReceipt{}, err
	}
	switch rec.State {
	case GrantCancelled, GrantStopped:
		if rec.StopReceipt != nil {
			return *rec.StopReceipt, nil
		}
		receipt := StopReceipt{
			ActionID: rec.ActionID, TaskID: rec.TaskID, TargetNode: rec.TargetNode,
			Resource: rec.Resource, Reason: reason, Confirmed: true, At: g.engine.now(),
		}
		if err := g.engine.AcknowledgeStop(ctx, actionID, receipt); err != nil {
			return StopReceipt{}, err
		}
		return receipt, nil
	case GrantInFlight:
		stopped, err := g.launcher.Stop(ctx, actionID)
		if err != nil || !stopped {
			return StopReceipt{}, ErrGrantStopUnconfirmed
		}
		receipt := StopReceipt{
			ActionID: rec.ActionID, TaskID: rec.TaskID, TargetNode: rec.TargetNode,
			Resource: rec.Resource, Reason: reason, Confirmed: true, At: g.engine.now(),
		}
		if err := g.engine.AcknowledgeStop(ctx, actionID, receipt); err != nil {
			return StopReceipt{}, err
		}
		return receipt, nil
	case GrantUnknown:
		state, err := g.launcher.Probe(ctx, actionID)
		if err != nil {
			return StopReceipt{}, ErrGrantStopUnconfirmed
		}
		switch state {
		case ProcessRunning:
			stopped, err := g.launcher.Stop(ctx, actionID)
			if err != nil || !stopped {
				return StopReceipt{}, ErrGrantStopUnconfirmed
			}
		case ProcessGone, ProcessExited:
		default:
			return StopReceipt{}, ErrGrantStopUnconfirmed
		}
		receipt := StopReceipt{
			ActionID: rec.ActionID, TaskID: rec.TaskID, TargetNode: rec.TargetNode,
			Resource: rec.Resource, Reason: reason, Confirmed: true, At: g.engine.now(),
		}
		if err := g.engine.AcknowledgeStop(ctx, actionID, receipt); err != nil {
			return StopReceipt{}, err
		}
		return receipt, nil
	default:
		return StopReceipt{}, ErrGrantStopUnconfirmed
	}
}

// Prepare 在目标闸门内登记准备记录并锁住资源；与 Start/Stop/Cancel 共用
// 同一把锁，保证本地停止与启动按序生效。
func (g *TargetGate) Prepare(ctx context.Context, req GrantRequest) (GrantRecord, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.engine.Prepare(ctx, req)
}

// Commit 在目标闸门内按控制端决定签发一次性许可。
func (g *TargetGate) Commit(ctx context.Context, actionID string, decision GrantDecision) (ExecutionPermit, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.engine.CommitGrant(ctx, actionID, decision)
}

// Cancel 在目标闸门内按序取消同一 task 上尚未启动的许可。
func (g *TargetGate) Cancel(ctx context.Context, taskID, actionID, reason string) (GrantRecord, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.engine.Cancel(ctx, taskID, actionID, reason)
}

// Disconnect 在目标闸门内让绑定到该连接的许可失效。
func (g *TargetGate) Disconnect(ctx context.Context, connectionID string) ([]GrantRecord, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.engine.Disconnect(ctx, connectionID)
}

// Record 读取生产许可台账中的记录，供启动前绑定核对与观测。
func (g *TargetGate) Record(actionID string) (GrantRecord, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.engine.Record(actionID)
}
