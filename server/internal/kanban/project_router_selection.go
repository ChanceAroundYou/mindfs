package kanban

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"mindfs/server/internal/controlsync/projectref"
)

// Only the bound project main dialog overrides the node defaults. The binding
// already exists (and its schema has been loaded) before any production turn.
func (s *Service) ProjectRouterConfig(ref projectref.ProjectRef) RouterConfig {
	cfg := s.RouterConfig()
	if ref.RootID == "" || ref.ProjectID == "" {
		return cfg
	}
	s.mu.Lock()
	store := s.stores[ref.RootID]
	s.mu.Unlock()
	if store == nil {
		return cfg
	}
	var agent, model string
	err := store.db.QueryRow(`SELECT agent,model FROM project_router_selection
 WHERE node_id=? AND root_id=? AND project_id=? AND root_instance=? AND revision=?`, ref.NodeID, ref.RootID, ref.ProjectID, ref.RootInstance, ref.Revision).Scan(&agent, &model)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg
	}
	if err != nil || (agent != "claude" && agent != "codex") {
		// Never route a project prompt to the default provider on a failed lookup.
		cfg.Agent, cfg.Model = "unavailable", ""
		return cfg
	}
	if cfg.Agent != agent || cfg.Model != model {
		cfg.Effort = ""
	}
	cfg.Agent, cfg.Model = agent, model
	return cfg
}

func (s *Service) SelectProjectRouter(ctx context.Context, c ProjectContext, agent, model string) error {
	if c.ContextKey != ProjectMainContextKey || c.TaskID != "" || (agent != "claude" && agent != "codex") {
		return ErrProjectInvalidRef
	}
	rs := s.RouterServiceForRoot(c.RootID)
	if rs == nil {
		return ErrRouterUnavailable
	}
	gate := rs.projectGate(ProjectContextLaneKey(c.ProjectID, c.ContextKey))
	select {
	case gate <- struct{}{}:
		defer gate.release()
	default:
		return ErrProjectContextTurnActive
	}
	bound, ok, err := s.ResolveProjectContext(ctx, c.RootID, c.ProjectID, c.ContextKey)
	if err != nil {
		return err
	}
	if !ok || bound != c {
		return ErrProjectInvalidRef
	}
	if current := s.ProjectRouterConfig(c.Ref); current.Agent == agent && current.Model == model {
		return nil
	}
	rec, err := rs.store.ProjectContextSession(ctx, c.ProjectID, c.ContextKey)
	if err != nil {
		return err
	}
	// Retain the logical session and inbox. A different SDK needs a fresh
	// runtime and a full history on its first turn, never the prior delta cursor.
	if rec != nil && rec.Status != RouterSessionClosed {
		if runtime := rs.agent(); runtime != nil && rec.SessionKey != "" {
			closeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if err := runtime.CloseRouterSession(closeCtx, c.RootID, rec.SessionKey); err != nil {
				return err
			}
		}
		if err := rs.store.UpdateProjectContextSessionStatus(ctx, c.ProjectID, c.ContextKey, RouterSessionClosed, "project agent changed"); err != nil {
			return err
		}
	}
	store, err := s.taskStore(c.RootID)
	if err != nil {
		return err
	}
	result, err := store.db.ExecContext(ctx, `INSERT INTO project_router_selection
 (node_id,root_id,project_id,root_instance,revision,agent,model)
 SELECT node_id,root_id,project_id,root_instance,revision,?,? FROM project_contexts
 WHERE node_id=? AND root_id=? AND project_id=? AND root_instance=? AND revision=? AND context_key=? AND owner_id=?
 ON CONFLICT(node_id,root_id,project_id,root_instance,revision) DO UPDATE SET agent=excluded.agent,model=excluded.model`,
		agent, model, c.NodeID, c.RootID, c.ProjectID, c.RootInstance, c.Revision, c.ContextKey, c.OwnerID)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return ErrProjectInvalidRef
	}
	return nil
}

func (rs *RouterService) turnRouterConfig(c ProjectContext, in ProjectContextRunInput) (RouterConfig, error) {
	cfg := rs.service.RouterConfig()
	if c.ContextKey == ProjectMainContextKey {
		cfg = rs.service.ProjectRouterConfig(c.Ref)
		if cfg.Agent == "unavailable" {
			return cfg, ErrRouterUnavailable
		}
	}
	return cfg.Normalized().WithSelection(in.Agent, in.Model, in.Effort), nil
}
