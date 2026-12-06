package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"mindfs/server/internal/agentgw"
)

const callerTokenHeaderName = "X-MindFS-Caller-Token"

// handleLocalAgentWhoami returns the identity resolved from the caller token.
func (h *HTTPHandler) handleLocalAgentWhoami(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.localAgentCaller(w, r)
	if !ok {
		return
	}
	respondJSON(w, http.StatusOK, identity)
}

// handleLocalAgentStatus reports the daemon's local status.
func (h *HTTPHandler) handleLocalAgentStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.localAgentCaller(w, r); !ok {
		return
	}
	if h.LocalAdmin == nil {
		respondError(w, http.StatusServiceUnavailable, errors.New("local admin not available on this node"))
		return
	}
	status, err := h.LocalAdmin.Status(r.Context())
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, status)
}

// handleLocalAgentNodes lists nodes through the control plane.
func (h *HTTPHandler) handleLocalAgentNodes(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.localAgentCaller(w, r)
	if !ok {
		return
	}
	if h.AgentRouter == nil {
		respondError(w, http.StatusServiceUnavailable, errors.New("agent gateway router not available"))
		return
	}
	resp, err := h.AgentRouter.DoControlPlane(r.Context(), identity.UserID, http.MethodGet, "/api/nodes", nil)
	h.writeAgentResponse(w, resp, err)
}

// handleLocalAgentRoots lists, registers, or removes roots. The request body for
// POST and DELETE carries a JSON object with a "root" (or "path") field. When
// ?node=<name> points at another node, the request is forwarded via AgentRouter.
func (h *HTTPHandler) handleLocalAgentRoots(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.localAgentCaller(w, r)
	if !ok {
		return
	}
	if targetNode := strings.TrimSpace(r.URL.Query().Get("node")); targetNode != "" &&
		targetNode != strings.TrimSpace(h.NodeName) && targetNode != strings.TrimSpace(h.NodeID) {
		h.forwardLocalAgentRoots(w, r, identity, targetNode)
		return
	}
	if h.AppContext == nil || h.AppContext.Dirs == nil {
		respondError(w, http.StatusServiceUnavailable, errors.New("root registry not available"))
		return
	}
	switch r.Method {
	case http.MethodGet:
		respondJSON(w, http.StatusOK, h.AppContext.Dirs.List())
	case http.MethodPost:
		var body struct {
			Root string `json:"root"`
			Path string `json:"path"`
		}
		if err := decodeLocalJSON(w, r, &body); err != nil {
			respondError(w, http.StatusBadRequest, err)
			return
		}
		target := strings.TrimSpace(body.Root)
		if target == "" {
			target = strings.TrimSpace(body.Path)
		}
		info, err := h.AppContext.Dirs.Upsert(target)
		if err != nil {
			respondError(w, http.StatusBadRequest, err)
			return
		}
		respondJSON(w, http.StatusCreated, info)
	case http.MethodDelete:
		var body struct {
			Root string `json:"root"`
			Path string `json:"path"`
		}
		if err := decodeLocalJSON(w, r, &body); err != nil {
			respondError(w, http.StatusBadRequest, err)
			return
		}
		target := strings.TrimSpace(body.Root)
		if target == "" {
			target = strings.TrimSpace(body.Path)
		}
		info, err := h.AppContext.Dirs.Remove(target)
		if err != nil {
			respondError(w, http.StatusBadRequest, err)
			return
		}
		respondJSON(w, http.StatusOK, info)
	default:
		respondError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
	}
}

func (h *HTTPHandler) forwardLocalAgentRoots(w http.ResponseWriter, r *http.Request, identity agentgw.CallerIdentity, targetNode string) {
	if h.AgentRouter == nil {
		respondError(w, http.StatusServiceUnavailable, errors.New("agent gateway router not available"))
		return
	}
	var payload []byte
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost, http.MethodDelete:
		var body struct {
			Root string `json:"root"`
			Path string `json:"path"`
		}
		if err := decodeLocalJSON(w, r, &body); err != nil {
			respondError(w, http.StatusBadRequest, err)
			return
		}
		target := strings.TrimSpace(body.Root)
		if target == "" {
			target = strings.TrimSpace(body.Path)
		}
		encoded, err := json.Marshal(map[string]string{"path": target})
		if err != nil {
			respondError(w, http.StatusBadRequest, err)
			return
		}
		payload = encoded
	default:
		respondError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
		return
	}
	resp, err := h.AgentRouter.DoNode(r.Context(), identity.UserID, targetNode, r.Method, "/api/dirs", payload)
	h.writeAgentResponse(w, resp, err)
}

// localAgentCaller enforces the loopback guard plus the local CLI token, then
// resolves the caller identity. An absent caller token is a headless session
// (operator_tty when X-MindFS-CLI-TTY is 1); a present but unknown token is an
// expired token, which the caller must re-issue.
func (h *HTTPHandler) localAgentCaller(w http.ResponseWriter, r *http.Request) (agentgw.CallerIdentity, bool) {
	write := r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete
	if !h.localGuard(w, r, write) {
		return agentgw.CallerIdentity{}, false
	}
	if !h.localAgentCLITokenOK(r) {
		respondError(w, http.StatusForbidden, errors.New("missing or invalid local CLI token"))
		return agentgw.CallerIdentity{}, false
	}

	rawToken := strings.TrimSpace(r.Header.Get(callerTokenHeaderName))
	if rawToken == "" {
		role := agentgw.RoleHeadless
		if strings.TrimSpace(r.Header.Get("X-MindFS-CLI-TTY")) == "1" {
			role = agentgw.RoleOperatorTTY
		}
		return agentgw.CallerIdentity{NodeName: h.NodeName, Role: role}, true
	}
	if h.CallerRegistry == nil {
		respondError(w, http.StatusUnauthorized, errors.New("caller_token_expired"))
		return agentgw.CallerIdentity{}, false
	}
	identity, ok := h.CallerRegistry.Resolve(rawToken)
	if !ok {
		respondError(w, http.StatusUnauthorized, errors.New("caller_token_expired"))
		return agentgw.CallerIdentity{}, false
	}
	return identity, true
}

func (h *HTTPHandler) localAgentCLITokenOK(r *http.Request) bool {
	token := strings.TrimSpace(h.LocalCLIToken)
	if token == "" {
		return false
	}
	got := []byte(strings.TrimSpace(r.Header.Get(localCLIHeaderName)))
	return subtle.ConstantTimeCompare(got, []byte(token)) == 1
}

func (h *HTTPHandler) writeAgentResponse(w http.ResponseWriter, resp agentgw.Response, err error) {
	if err != nil {
		respondError(w, http.StatusBadGateway, err)
		return
	}
	for key, values := range resp.Header {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	status := resp.StatusCode
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	if len(resp.Body) > 0 {
		_, _ = w.Write(resp.Body)
	}
}
