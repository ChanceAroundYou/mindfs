package api

import (
	"net/http"
	"strings"
)

// handleAntigravityQuotaGet returns the account quota windows printed by
// `agy -p /quota`. Codex has its own endpoint because its data comes from the
// app-server SDK; both feed the same composer chip.
func (h *HTTPHandler) handleAntigravityQuotaGet(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.AppContext == nil || h.AppContext.GetAgentPool() == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("agent pool not configured"))
		return
	}
	agentName := strings.TrimSpace(r.URL.Query().Get("agent"))
	if agentName == "" {
		agentName = "antigravity"
	}
	quota, err := h.AppContext.GetAgentPool().AntigravityQuota(r.Context(), agentName)
	if err != nil {
		respondError(w, http.StatusBadGateway, errInvalidRequest(err.Error()))
		return
	}
	respondJSON(w, http.StatusOK, quota)
}
