package api

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodes"
)

// localNodeAdmin is intentionally available to direct local callers; relay
// enrollment is controller-owned and never exposed through a relay or proxy.
func (h *HTTPHandler) localNodeAdmin(w http.ResponseWriter, r *http.Request) bool {
	if _, ok := h.localAgentCaller(w, r); !ok {
		return false
	}
	if !isDirectLoopbackRequest(r) || !h.localAgentIsController() || h.nodesStore() == nil {
		respondError(w, http.StatusForbidden, errInvalidRequest("local controller required"))
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	return true
}

func (h *HTTPHandler) handleLocalNodeRegister(w http.ResponseWriter, r *http.Request) {
	if !h.localNodeAdmin(w, r) {
		return
	}
	var cmd struct {
		Name     string `json:"name"`
		Role     string `json:"role"`
		RelayURL string `json:"relay_url"`
	}
	if !decodeProjectCommand(w, r, &cmd) {
		return
	}
	cmd.Name = strings.TrimSpace(cmd.Name)
	u, parseErr := url.Parse(strings.TrimSpace(cmd.RelayURL))
	if !controlsync.ValidRelayName(cmd.Name) || (cmd.Role != "worker" && cmd.Role != "edge") || parseErr != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("name, worker/edge role and relay_url required"))
		return
	}
	id, err := uuid.NewRandom()
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	node := nodes.NodeConnection{ID: id.String(), InstanceID: id.String(), Name: cmd.Name, Role: cmd.Role, RelayURL: cmd.RelayURL, Remote: true}
	saved, conflict, taken, err := h.nodesStore().CreateUnique(node)
	if taken {
		respondNodeNameTaken(w, conflict)
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	h.broadcastNodesChanged()
	respondJSON(w, http.StatusCreated, saved)
}

func (h *HTTPHandler) handleLocalNodeIssueToken(w http.ResponseWriter, r *http.Request) {
	if !h.localNodeAdmin(w, r) {
		return
	}
	if !h.NodeRole.Capabilities().AcceptsEnrollment || h.EnrollmentTokens == nil {
		respondError(w, http.StatusForbidden, errInvalidRequest("enrollment requires controller"))
		return
	}
	var cmd struct {
		Name     string `json:"name"`
		TTLHours int    `json:"ttl_hours"`
	}
	if !decodeProjectCommand(w, r, &cmd) {
		return
	}
	name := strings.TrimSpace(cmd.Name)
	ttl, err := enrollmentTTL(cmd.TTLHours)
	if name == "" || err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("valid name and ttl_hours required"))
		return
	}
	var found []nodes.NodeConnection
	for _, n := range h.nodesStore().List() {
		if n.Name == name {
			found = append(found, n)
		}
	}
	if len(found) != 1 || (found[0].Role != "worker" && found[0].Role != "edge") {
		respondError(w, http.StatusNotFound, errInvalidRequest("registered worker or edge not found"))
		return
	}
	node := found[0]
	instanceID := node.ID
	issued, err := h.EnrollmentTokens.IssueRelayToken(r.Context(), instanceID, node.Role, node.Name, ttl)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusCreated, enrollmentTokenResponse{RelayTokenIssued: issued, ExpiresAt: time.Now().Add(ttl).UTC()})
}

// handleLocalNodeOnline reports whether the named node has an active relay tunnel.
func (h *HTTPHandler) handleLocalNodeOnline(w http.ResponseWriter, r *http.Request) {
	if !h.localNodeAdmin(w, r) {
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("name required"))
		return
	}
	for _, n := range h.nodesStore().List() {
		if n.Name == name {
			instance := n.InstanceID
			if instance == "" {
				instance = n.ID
			}
			online := h.ControlSyncRelay != nil && h.ControlSyncRelay.Hub() != nil && h.ControlSyncRelay.Hub().Online(instance)
			respondJSON(w, http.StatusOK, map[string]any{"name": name, "online": online})
			return
		}
	}
	respondError(w, http.StatusNotFound, errInvalidRequest("node not found"))
}

func (h *HTTPHandler) handleLocalNodeSetURL(w http.ResponseWriter, r *http.Request) {
	if !h.localNodeAdmin(w, r) {
		return
	}
	var cmd struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if !decodeProjectCommand(w, r, &cmd) {
		return
	}
	name, value := strings.TrimSpace(cmd.Name), strings.TrimSpace(cmd.URL)
	if name == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("node name required"))
		return
	}
	if value != "" {
		u, err := url.Parse(value)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			respondError(w, http.StatusBadRequest, errInvalidRequest("invalid direct URL"))
			return
		}
	}
	node, err := h.nodesStore().SetDirectURL(name, value)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	h.broadcastNodesChanged()
	respondJSON(w, http.StatusOK, node)
}
