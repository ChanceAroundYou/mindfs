package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	agentpkg "mindfs/server/internal/agent"
	"mindfs/server/internal/preferences"
)

type sessionNamingPreferenceRequest struct {
	Agent    string `json:"agent"`
	Model    string `json:"model"`
	Disabled bool   `json:"disabled"`
}

type idleSessionResourceReleasePreferenceRequest struct {
	Hours int `json:"hours"`
}

type newProjectMetaLocationPreferenceRequest struct {
	Location string `json:"location"`
}

func (h *HTTPHandler) handleNewProjectMetaLocationPreferenceGet(w http.ResponseWriter, _ *http.Request) {
	if h.AppContext == nil || h.AppContext.GetPreferences() == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("preferences not configured"))
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"location": h.AppContext.GetPreferences().NewProjectMetaLocation()})
}

func (h *HTTPHandler) handleNewProjectMetaLocationPreferencePut(w http.ResponseWriter, r *http.Request) {
	if h.AppContext == nil || h.AppContext.GetPreferences() == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("preferences not configured"))
		return
	}
	var req newProjectMetaLocationPreferenceRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}
	if err := h.AppContext.GetPreferences().UpdateNewProjectMetaLocation(req.Location); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"location": h.AppContext.GetPreferences().NewProjectMetaLocation()})
}

func (h *HTTPHandler) handleIdleSessionResourceReleasePreferenceGet(w http.ResponseWriter, _ *http.Request) {
	if h.AppContext == nil || h.AppContext.GetPreferences() == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("preferences not configured"))
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"hours": h.AppContext.GetPreferences().IdleSessionResourceReleaseHours(),
	})
}

func (h *HTTPHandler) handleIdleSessionResourceReleasePreferencePut(w http.ResponseWriter, r *http.Request) {
	if h.AppContext == nil || h.AppContext.GetPreferences() == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("preferences not configured"))
		return
	}
	var req idleSessionResourceReleasePreferenceRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}
	if req.Hours <= 0 || req.Hours > preferences.MaxIdleSessionResourceReleaseHours {
		respondError(w, http.StatusBadRequest, errInvalidRequest("hours are out of range"))
		return
	}
	if err := h.AppContext.GetPreferences().UpdateIdleSessionResourceReleaseHours(req.Hours); err != nil {
		respondError(w, http.StatusInternalServerError, errInvalidRequest(err.Error()))
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"hours": req.Hours})
}

func (h *HTTPHandler) handleSessionNamingPreferenceGet(w http.ResponseWriter, _ *http.Request) {
	if h.AppContext == nil || h.AppContext.GetPreferences() == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("preferences not configured"))
		return
	}
	pref := h.AppContext.GetPreferences().SessionNamingDefaults()
	respondJSON(w, http.StatusOK, map[string]any{
		"agent":    pref.Agent,
		"model":    pref.Model,
		"disabled": pref.Disabled,
	})
}

func (h *HTTPHandler) handleSessionNamingPreferencePut(w http.ResponseWriter, r *http.Request) {
	if h.AppContext == nil || h.AppContext.GetPreferences() == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("preferences not configured"))
		return
	}
	var req sessionNamingPreferenceRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}
	req.Agent = strings.TrimSpace(req.Agent)
	req.Model = strings.TrimSpace(req.Model)
	if req.Agent == "" && !req.Disabled {
		respondError(w, http.StatusBadRequest, errInvalidRequest("session naming agent is required"))
		return
	}
	if !req.Disabled {
		if h.AppContext.GetProber() == nil {
			respondError(w, http.StatusServiceUnavailable, errInvalidRequest("agent status not configured"))
			return
		}
		validAgent := false
		validModel := req.Model == ""
		for _, status := range h.AppContext.GetProber().GetInstalledStatuses() {
			if strings.TrimSpace(status.Name) != req.Agent {
				continue
			}
			validAgent = true
			if req.Model != "" {
				for _, model := range status.Models {
					if strings.TrimSpace(model.ID) == req.Model {
						validModel = true
						break
					}
				}
			}
			break
		}
		if !validAgent {
			respondError(w, http.StatusBadRequest, errInvalidRequest("session naming agent is not installed"))
			return
		}
		if !validModel {
			respondError(w, http.StatusBadRequest, errInvalidRequest("session naming model is not supported by the selected agent"))
			return
		}
	}
	if err := h.AppContext.GetPreferences().UpdateSessionNamingDefaults(req.Agent, req.Model, req.Disabled); err != nil {
		respondError(w, http.StatusInternalServerError, errInvalidRequest(err.Error()))
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"agent":    req.Agent,
		"model":    req.Model,
		"disabled": req.Disabled,
	})
}

type corsPreferenceRequest struct {
	Mode         string   `json:"mode"`
	AllowOrigins []string `json:"allow_origins"`
}

func (h *HTTPHandler) handleCORSPreferenceGet(w http.ResponseWriter, _ *http.Request) {
	if h.AppContext == nil || h.AppContext.GetPreferences() == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("preferences not configured"))
		return
	}
	prefs := h.AppContext.GetPreferences()
	mode := prefs.CORSMode()
	if mode == "" {
		mode = "open"
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"mode":          mode,
		"allow_origins": prefs.CORSAllowOrigins(),
	})
}

func (h *HTTPHandler) handleCORSPreferencePut(w http.ResponseWriter, r *http.Request) {
	if h.AppContext == nil || h.AppContext.GetPreferences() == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("preferences not configured"))
		return
	}
	var req corsPreferenceRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}
	if err := h.AppContext.GetPreferences().UpdateCORSPreferences(req.Mode, req.AllowOrigins); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}
	prefs := h.AppContext.GetPreferences()
	mode := prefs.CORSMode()
	if mode == "" {
		mode = "open"
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"mode":          mode,
		"allow_origins": prefs.CORSAllowOrigins(),
	})
}

type agentDefaultsRequest struct {
	Agent string `json:"agent"`
	Model string `json:"model"`
}

// handleAgentDefaultsPut 写入用户显式选择的默认模型。model 为空（或 default）
// 表示清除显式设置，让界面回到 provider 解析出的配置默认。
func (h *HTTPHandler) handleAgentDefaultsPut(w http.ResponseWriter, r *http.Request) {
	if h.AppContext == nil || h.AppContext.GetPreferences() == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("preferences not configured"))
		return
	}
	var req agentDefaultsRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}
	agentName := strings.TrimSpace(req.Agent)
	if agentName == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("agent required"))
		return
	}
	model := strings.TrimSpace(req.Model)
	if strings.EqualFold(model, "default") {
		model = ""
	}
	prefs := h.AppContext.GetPreferences()
	if model != "" {
		if prober := h.AppContext.GetProber(); prober != nil {
			if status, ok := prober.GetStatus(agentName); ok && len(status.Models) > 0 {
				statuses := prefs.ApplyAgentDefaults([]agentpkg.Status{status})
				if !agentpkg.ModelInStatusModels(statuses[0], model) {
					respondError(w, http.StatusBadRequest, errInvalidRequest("unknown model"))
					return
				}
			}
		}
	}
	if err := prefs.SetAgentDefaultModel(agentName, model); err != nil {
		respondError(w, http.StatusInternalServerError, errInvalidRequest(err.Error()))
		return
	}
	h.AppContext.BroadcastAgentStatusChanged(agentName)
	respondJSON(w, http.StatusOK, map[string]any{"agent": agentName, "model": model})
}
