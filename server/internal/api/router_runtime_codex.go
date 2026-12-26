package api

import (
	"context"
	"errors"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/kanban"
)

func (s *AppContext) checkCodexTaskRouter(req kanban.RouterAgentRequest) error {
	if s.Agents == nil {
		return errors.New("Codex router requires an agent pool")
	}
	def, ok := s.Agents.Config().GetAgent("codex")
	if !ok || (def.Protocol != "" && def.Protocol != agent.ProtocolCodexSDK) {
		return errors.New("Codex router requires the Codex adapter")
	}
	if len(req.Tools) == 0 {
		return errors.New("Codex router requires task tools")
	}
	if req.ReadOnly && (req.Cwd != "" || len(req.Tools) != 1 || req.Tools[0].Name != "router_read_file" || req.Tools[0].Class != kanban.RouterToolRead || req.Tools[0].Mutability != kanban.RouterToolReadOnly || req.Tools[0].Handler == nil) {
		return errors.New("Codex verifier requires the scoped file reader only")
	}
	return nil
}

// The task and verifier share the turn validation mechanism, never their handlers.
func (s *AppContext) bindCodexTaskTools(ctx context.Context, root, key string, specs []kanban.RouterToolSpec) ([]types.ToolSpec, func()) {
	// 旧 Claude 句柄按任务 key 现查，不能让它们找到 Codex 新一轮的 collector。
	key = "codex-turn:" + key
	b := s.projectRouterToolBindings(root, key)
	_, release := b.BeginTurn(key, specs, func(callCtx context.Context, _ string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return callCtx.Err()
	})
	return routerAgentToolSpecs(s.projectRouterToolHandles(root, key)), func() {
		release()
		s.mu.Lock()
		defer s.mu.Unlock()
		k := projectContextBindingsKey(root, key)
		b.mu.RLock()
		defer b.mu.RUnlock()
		if s.routerTools[k] == b && b.activeTurn == nil && len(b.specs) == 0 {
			delete(s.routerTools, k)
		}
	}
}
