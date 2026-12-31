package api

import (
	"encoding/json"
	"io"
	"net/http"

	"mindfs/server/internal/agent"
)

const maxAGYNativeCompactRequestBytes int64 = 1024

func (h *HTTPHandler) handleAGYNativeCompactGet(w http.ResponseWriter, r *http.Request) {
	setting, err := h.agyNativeCompactSetting()
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("native compact setting unavailable"))
		return
	}
	respondJSON(w, http.StatusOK, setting)
}

func (h *HTTPHandler) handleAGYNativeCompactPut(w http.ResponseWriter, r *http.Request) {
	enabled, err := decodeAGYNativeCompactSetting(w, r)
	if err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid native compact setting"))
		return
	}
	pool := h.agentPool()
	if pool == nil {
		respondJSON(w, http.StatusServiceUnavailable, agent.AGYNativeCompactSetting{})
		return
	}
	setting, err := pool.SetAGYNativeCompactEnabled(enabled)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("native compact setting unavailable"))
		return
	}
	if !setting.Available {
		respondJSON(w, http.StatusServiceUnavailable, setting)
		return
	}
	respondJSON(w, http.StatusOK, setting)
}

func (h *HTTPHandler) agyNativeCompactSetting() (agent.AGYNativeCompactSetting, error) {
	pool := h.agentPool()
	if pool == nil {
		return agent.AGYNativeCompactSetting{}, nil
	}
	return pool.AGYNativeCompactSetting()
}

func (h *HTTPHandler) agentPool() *agent.Pool {
	if h == nil || h.AppContext == nil {
		return nil
	}
	return h.AppContext.GetAgentPool()
}

func decodeAGYNativeCompactSetting(w http.ResponseWriter, r *http.Request) (bool, error) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAGYNativeCompactRequestBytes))
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		return false, errInvalidRequest("invalid object")
	}
	seen := false
	var enabled bool
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return false, err
		}
		key, ok := token.(string)
		if !ok || key != "enabled" || seen {
			return false, errInvalidRequest("invalid object field")
		}
		seen = true
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return false, err
		}
		if string(raw) != "true" && string(raw) != "false" {
			return false, errInvalidRequest("enabled must be boolean")
		}
		enabled = string(raw) == "true"
	}
	closing, err := decoder.Token()
	if err != nil || closing != json.Delim('}') || !seen {
		return false, errInvalidRequest("invalid object")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return false, errInvalidRequest("trailing data")
	}
	return enabled, nil
}
