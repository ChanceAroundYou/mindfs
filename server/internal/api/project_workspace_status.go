package api

import (
	"context"
	"net/http"
	"strings"

	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

// Native WebViews may send cross-site even for the user's own server.
// Open CORS alone must never grant arbitrary sites project access.
func (h *HTTPHandler) projectOriginAllowed(r *http.Request) bool {
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
		return true
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	prefs := h.AppContext.GetPreferences()
	if origin == "" || origin == "null" || !corsOriginAllowed(prefs, origin) {
		return false
	}
	switch origin {
	case "https://localhost", "capacitor://localhost":
		return true
	}
	if prefs != nil {
		for _, allowed := range prefs.CORSAllowOrigins() {
			if allowed != "*" && strings.EqualFold(strings.TrimSpace(allowed), origin) {
				return true
			}
		}
	}
	return false
}

// Never serialize the hidden Router transcript into the user-facing workspace.
type projectSessionStatus struct {
	Agent         string              `json:"agent,omitempty"`
	Model         string              `json:"model,omitempty"`
	Effort        string              `json:"effort,omitempty"`
	FastService   string              `json:"fast_service,omitempty"`
	ContextWindow types.ContextWindow `json:"context_window"`
	TokenUsage    *types.TokenUsage   `json:"token_usage,omitempty"`
}

func (s *AppContext) projectSessionStatus(ctx context.Context, c kanban.ProjectContext) *projectSessionStatus {
	if c.ContextKey != kanban.ProjectMainContextKey || c.SessionKey != kanban.ProjectContextSessionKey(c.ProjectID, c.ContextKey) {
		return nil
	}
	manager, err := s.GetSessionManager(c.RootID)
	if err != nil || manager == nil {
		return nil
	}
	current, _, err := manager.GetWindow(ctx, c.SessionKey, 0, 32, 32)
	if err != nil || current == nil || current.Type != session.TypeRouter {
		return nil
	}
	status := &projectSessionStatus{ContextWindow: current.LastContextWindow}
	for i := len(current.Exchanges) - 1; i >= 0; i-- {
		row := current.Exchanges[i]
		if row.Role != "agent" && row.Role != "assistant" {
			continue
		}
		if status.Agent == "" {
			status.Agent = row.Agent
		}
		if status.Model == "" && row.Model != "" && row.Agent == status.Agent {
			status.Model, status.Effort, status.FastService = row.Model, row.Effort, row.FastService
		}
		if status.TokenUsage == nil {
			status.TokenUsage = row.TokenUsage
		}
	}
	return status
}
