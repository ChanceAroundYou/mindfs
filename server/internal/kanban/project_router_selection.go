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
	var agent, model, effort, fast string
	err := store.db.QueryRow(`SELECT agent,model,effort,fast_service FROM project_router_selection
 WHERE node_id=? AND root_id=? AND project_id=? AND root_instance=? AND revision=?`, ref.NodeID, ref.RootID, ref.ProjectID, ref.RootInstance, ref.Revision).Scan(&agent, &model, &effort, &fast)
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
	if effort != "" {
		cfg.Effort = effort
	}
	cfg.Agent, cfg.Model, cfg.FastService = agent, model, fast
	return cfg
}

func (s *Service) SelectProjectRouter(ctx context.Context, c ProjectContext, agent, model string) error {
	return s.SelectProjectRouterSettings(ctx, c, agent, model, nil, nil)
}

// SelectProjectRouterEffort changes only future snapshots. The current runtime
// keeps the configuration it read at turn start, even during a long-running turn.
func (s *Service) SelectProjectRouterEffort(ctx context.Context, c ProjectContext, agent, model, effort string) error {
	return s.SelectProjectRouterSettings(ctx, c, agent, model, &effort, nil)
}

// SelectProjectRouterSettings saves one atomic choice. Omitted settings survive
// compatible changes. Reasoning belongs to the model, FAST to the agent.
func (s *Service) SelectProjectRouterSettings(ctx context.Context, c ProjectContext, agent, model string, effort, fast *string) error {
	if fast != nil && (agent != "codex" || (*fast != "on" && *fast != "off")) {
		return ErrProjectInvalidRef
	}
	if c.ContextKey != ProjectMainContextKey || c.TaskID != "" || (agent != "claude" && agent != "codex") {
		return ErrProjectInvalidRef
	}
	rs := s.RouterServiceForRoot(c.RootID)
	if rs == nil {
		return ErrRouterUnavailable
	}
	current := s.ProjectRouterConfig(c.Ref)
	sameModel := current.Agent == agent && current.Model == model
	if !sameModel {
		gate := rs.projectGate(ProjectContextLaneKey(c.ProjectID, c.ContextKey))
		select {
		case gate <- struct{}{}:
			defer gate.release()
		default:
			return ErrProjectContextTurnActive
		}
	}
	bound, ok, err := s.ResolveProjectContext(ctx, c.RootID, c.ProjectID, c.ContextKey)
	if err != nil {
		return err
	}
	if !ok || bound != c {
		return ErrProjectInvalidRef
	}
	if sameModel && effort == nil {
		// Explicitly choosing the node default is still a project selection.
		// Keep the effective reasoning level when no effort was supplied.
		effort = &current.Effort
	}
	if !sameModel {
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
	}
	nextFast := ""
	if fast != nil {
		nextFast = *fast
	} else if current.Agent == agent {
		nextFast = current.FastService
	}
	nextEffort := ""
	if effort != nil {
		nextEffort = *effort
	}
	store, err := s.taskStore(c.RootID)
	if err != nil {
		return err
	}
	result, err := store.db.ExecContext(ctx, `INSERT INTO project_router_selection
 (node_id,root_id,project_id,root_instance,revision,agent,model,effort,fast_service)
 SELECT node_id,root_id,project_id,root_instance,revision,?,?,?,? FROM project_contexts
 WHERE node_id=? AND root_id=? AND project_id=? AND root_instance=? AND revision=? AND context_key=? AND owner_id=?
 ON CONFLICT(node_id,root_id,project_id,root_instance,revision) DO UPDATE SET agent=excluded.agent,model=excluded.model,effort=excluded.effort,fast_service=excluded.fast_service`,
		agent, model, nextEffort, nextFast, c.NodeID, c.RootID, c.ProjectID, c.RootInstance, c.Revision, c.ContextKey, c.OwnerID)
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
