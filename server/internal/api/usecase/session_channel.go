package usecase

import (
	"context"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/session"
)

// Eligible adapters own a process per session, including dedicated ACP.
func (s *Service) sessionChannel(taskID, agentName string) string {
	cfg := s.runtimeContextConfig()
	if s.filesBoundary != nil || s.legacyRuntime || (taskID != "" && s.workerTurn == "") || cfg.Channels.Address() == "" || agentName == "" || s.runtimeUserID() == "" {
		return ""
	}
	pool := s.Registry.GetAgentPool()
	if pool == nil || !pool.SupportsSessionChannel(agentName) {
		return ""
	}
	return cfg.Channels.Address()
}

func (s *Service) bindSessionChannel(ctx context.Context, pool *agent.Pool, manager *session.Manager, current *session.Session, name string, runtime agenttypes.Session) func() {
	if manager == nil || current == nil || current.Type != session.TypeChat || current.ClosedAt != nil || s.sessionChannel(current.TaskID, name) == "" {
		return func() {}
	}
	id := s.runtimeCallerIdentity(current.Key, manager.Root().ID, current.TaskID, name)
	key := agentPoolSessionKey(id.SessionKey, name)
	ch := s.runtimeContextConfig().Channels
	pid := func() int {
		if ctx.Err() != nil {
			return 0
		}
		return pool.SessionChannelPID(key, runtime)
	}
	if s.workerTurn != "" {
		resolver, ok := s.Registry.(interface {
			WorkerChannel(context.Context, agentgw.CallerIdentity, string) (agentgw.CallerIdentity, func() bool)
		})
		if !ok {
			return ch.BindWorker(id, pid, nil)
		}
		worker, check := resolver.WorkerChannel(ctx, id, s.workerTurn)
		return ch.BindWorker(worker, pid, check)
	}
	return ch.Bind(id, pid)
}

// Keep eligibility local to this turn. A Service can be shared across roots.
func (s *Service) forRuntimeSession(cur *session.Session) *Service {
	if cur != nil && cur.Type == session.TypeChat && cur.ParentSessionKey == "" && cur.ClosedAt == nil {
		return s
	}
	copy := *s
	copy.legacyRuntime = true
	return &copy
}

func (s *Service) forRuntimeTurn(cur *session.Session, owner string) *Service {
	s = s.forRuntimeSession(cur)
	if owner == "" {
		return s
	}
	scoped := *s
	scoped.workerTurn = owner
	return &scoped
}

func (s *Service) releaseWorkerRuntime(pool *agent.Pool, current *session.Session, name string, runtime agenttypes.Session) func() {
	if s.filesBoundary != nil {
		return func() { _, _ = pool.RevokeWorker(s.filesBoundary.DelegationID, s.filesBoundary.Actor) }
	}
	if s.workerTurn == "" || s.sessionChannel(current.TaskID, name) == "" {
		return func() {}
	}
	return func() { pool.CloseFailedChannel(runtime) }
}

func (s *Service) prepareTurnBoundary(ctx context.Context, cur *session.Session, root, workspace, agentName string) error {
	if s.workerTurn == "" {
		return nil
	}
	provider, ok := s.Registry.(interface {
		WorkflowBoundary(context.Context, agentgw.CallerIdentity, string, string) (*agenttypes.WorkerBoundary, error)
	})
	if !ok {
		return nil
	}
	id := s.runtimeCallerIdentity(cur.Key, root, cur.TaskID, agentName)
	spec, err := provider.WorkflowBoundary(ctx, id, s.workerTurn, workspace)
	if err != nil {
		return err
	}
	s.filesBoundary = spec
	return nil
}
