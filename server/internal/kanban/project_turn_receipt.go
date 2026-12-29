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
	if turn.background {
		return nil
	}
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

func (rs *RouterService) sweepIdleProjectContexts(ctx context.Context, idleClose time.Duration, now time.Time) {
	if rs == nil || rs.store == nil {
		return
	}
	records, err := rs.store.ListProjectContextSessions(ctx, rs.rootID)
	if err != nil {
		return
	}
	for _, record := range records {
		if record == nil || record.Status != RouterSessionActive || record.LastTurnAt.IsZero() {
			continue
		}
		if now.Sub(record.LastTurnAt) < idleClose {
			continue
		}
		gate := rs.projectGate(ProjectContextLaneKey(record.ProjectID, record.ContextKey))
		select {
		case gate <- struct{}{}:
		default:
			continue
		}
		rs.closeProjectContextSession(ctx, record.ProjectID, record.ContextKey, "idle timeout")
		gate.release()
	}
}

func (rs *RouterService) closeProjectContextSession(ctx context.Context, projectID, contextKey, reason string) {
	if rs == nil || rs.store == nil {
		return
	}
	record, err := rs.store.ProjectContextSession(ctx, projectID, contextKey)
	if err != nil || record == nil {
		return
	}
	if agent := rs.agent(); agent != nil && record.SessionKey != "" {
		if err := agent.CloseRouterSession(ctx, record.RootID, record.SessionKey); err != nil {
			log.Printf("[router] project_context.close.error project=%s context=%s err=%v", projectID, contextKey, err)
		}
	}
	if err := rs.store.UpdateProjectContextSessionStatus(ctx, projectID, contextKey, RouterSessionClosed, ""); err != nil {
		log.Printf("[router] project_context.status.error project=%s context=%s err=%v", projectID, contextKey, err)
		return
	}
	log.Printf("[router] project_context.closed project=%s context=%s reason=%s", projectID, contextKey, reason)
}
