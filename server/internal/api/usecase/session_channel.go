package usecase

import (
	"context"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/session"
)

// Only transports with a dedicated SDK process can be admitted here. A
// shared ACP runtime keeps its existing authentication and role checks.
func (s *Service) sessionChannel(taskID, agentName string) string {
	cfg := s.runtimeContextConfig()
	if s.legacyRuntime || taskID != "" || cfg.Channels.Address() == "" || agentName == "" || s.runtimeUserID() == "" {
		return ""
	}
	pool := s.Registry.GetAgentPool()
	if pool == nil || !pool.SupportsDeveloperInstructions(agentName) {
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
	return s.runtimeContextConfig().Channels.Bind(id, func() int {
		if ctx.Err() != nil {
			return 0
		}
		return pool.SessionChannelPID(key, runtime)
	})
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
