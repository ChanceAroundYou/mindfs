package kanban

import (
	"context"
	"log"
	"strings"
	"time"
)

func (rs *RouterService) recordProjectContextSession(ctx context.Context, turn *ProjectContextTurn,
	c ProjectContext, config RouterConfig, promptHash, key string,
	result RouterAgentResult, status, errText string) *RouterSessionRecord {
	sessionKey := strings.TrimSpace(result.SessionKey)
	if sessionKey == "" {
		sessionKey = strings.TrimSpace(key)
	}
	if sessionKey == "" || rs == nil || rs.store == nil {
		return nil
	}
	record := &RouterSessionRecord{
		Scope: RouterScopeProject, ProjectID: c.ProjectID, ContextKey: c.ContextKey,
		OwnerID: c.ContextKey, ProjectOwnerID: c.OwnerID, TaskID: c.TaskID,
		RootID: turn.RootID, SessionKey: sessionKey, Agent: config.Agent, Model: config.Model,
		Effort: config.Effort, ConfigDir: result.ConfigDir, Cwd: result.Cwd,
		PromptHash: promptHash, Status: status, LastError: errText,
		LastTurnAt: time.Now().UTC(), AuthorizationVersion: turn.AuthorizationVersion(),
		TurnID: turn.TurnID,
	}
	if err := rs.store.UpsertProjectContextSession(ctx, record); err != nil {
		log.Printf("[router] project_context.session.upsert.error project=%s context=%s err=%v",
			c.ProjectID, c.ContextKey, err)
		return nil
	}
	return record
}
