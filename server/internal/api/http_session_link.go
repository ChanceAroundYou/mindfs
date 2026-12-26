package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/session"
)

// SessionLinkBinding pins the two endpoints to the same project revisions
// on the sending and receiving nodes. Only the sender service fills it.
type SessionLinkBinding struct {
	UserID string                 `json:"user_id"`
	From   controlsync.ProjectRef `json:"from"`
	To     controlsync.ProjectRef `json:"to"`
}

// Use the ID registered with the controller, not a display name or hostname.
func (h *HTTPHandler) sessionLinkNode() string {
	if h.NodeRole.IsController() {
		return h.NodeID
	}
	return lifecycleExecutionInstance(h)
}

func (h *HTTPHandler) postSessionLink(w http.ResponseWriter, r *http.Request, id agentgw.CallerIdentity, peer agentgw.Node, suffix string, body []byte, binding SessionLinkBinding) {
	from := h.sessionLinkNode()
	key := sessionKeyFromSuffix(suffix)
	if !h.DispatchRemoteEnabled || strings.TrimSpace(h.DispatchNodeToken) == "" || peer.ID == "" || from == "" ||
		from == peer.ID || suffix != "/"+key+"/messages" || strings.ContainsAny(key, "?#%\\") {
		writeLifecycleFailure(w, http.StatusForbidden, "session_link_unavailable", "authenticated session route unavailable")
		return
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid session message"))
		return
	}
	// Require the recipient to check node identity and the sending profile.
	fields["session_link_target"], _ = json.Marshal(peer.ID)
	if binding != (SessionLinkBinding{}) {
		fields["session_link_projects"], _ = json.Marshal(binding)
	}
	data, err := json.Marshal(fields)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	resp, err := h.AgentRouter.PostSessionLink(r.Context(), peer, id.UserID, "/api/sessions"+suffix, data, map[string]string{
		lifecycleOriginNodeHeaderName: from, dispatchNodeTokenHeader: h.DispatchNodeToken,
	})
	h.writeAgentResponse(w, resp, err)
}

func (h *HTTPHandler) validSessionLink(r *http.Request, target string, sender *session.ExchangeSender, root, key string, binding SessionLinkBinding) bool {
	from := r.Header.Get(lifecycleOriginNodeHeaderName)
	return h.AcceptSessionLink != nil && target != "" && target == h.sessionLinkNode() && from != "" && from != target &&
		len(r.Header.Values(lifecycleOriginNodeHeaderName)) == 1 && len(r.Header.Values(dispatchNodeTokenHeader)) == 1 &&
		h.lifecycleNodeTokenOK(r) && sender != nil && sender.FromRole == string(agentgw.RoleChat) && sender.FromTaskID == "" && sender.HopDepth > 0 &&
		h.AcceptSessionLink(r.Context(), from, sender.FromRootID, sender.FromSessionKey, root, key, binding)
}
