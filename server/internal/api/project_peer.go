package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
)

// projectPeerCommand carries a read-only request bound to a verified project.
type projectPeerCommand struct {
	Target  string                 `json:"target"`
	Account string                 `json:"account"`
	Root    string                 `json:"root"`
	Action  agentgw.ActionKind     `json:"action"`
	Receipt string                 `json:"receipt,omitempty"`
	Ref     controlsync.ProjectRef `json:"project_ref"`
}

func (h *HTTPHandler) forwardProjectCommand(w http.ResponseWriter, r *http.Request, id agentgw.CallerIdentity, action agentgw.ActionKind, q url.Values) {
	target := q.Get("node")
	from := h.sessionLinkNode()
	root := q.Get("root")
	if target == "" || len(q["node"]) != 1 || strings.TrimSpace(target) != target || q.Has("task") {
		respondError(w, 400, errInvalidRequest("invalid project command target"))
		return
	}
	if action != agentgw.ActionProjectRouterStatus {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("remote project write unavailable"))
		return
	}
	if !h.DispatchRemoteEnabled || h.DispatchNodeToken == "" || from == "" || h.AgentRouter == nil {
		respondError(w, 400, errInvalidRequest("project peer connection unavailable"))
		return
	}
	peer, ok := h.AgentRouter.SessionPeer(r.Context(), target)
	if !ok || peer.ID == from {
		respondError(w, 400, errInvalidRequest("unknown or ambiguous project peer"))
		return
	}
	if h.ProjectRefs == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("verified project reference unavailable"))
		return
	}
	ref, err := h.ProjectRefs.ResolveProjectRef(peer.ID, root)
	if err != nil || ref.ProjectID == "" || ref.RootInstance == "" || ref.Revision <= 0 {
		respondError(w, http.StatusForbidden, errInvalidRequest("verified project reference unavailable"))
		return
	}
	meta := parseLocalAgentGovernanceMeta(r, nil)
	in := agentgw.PolicyInput{Caller: id, TargetNode: peer.ID, TargetRootID: root, TargetSessionKey: id.SessionKey, Action: action, Confirm: meta.Confirm, Reason: meta.Reason}
	if _, ok = h.enforceLocalAgentPolicy(w, r, in, string(action), map[string]any{"root_id": root, "node": peer.ID}); !ok {
		return
	}
	current, err := h.ProjectRefs.ResolveProjectRef(peer.ID, root)
	if err != nil || current != ref {
		respondError(w, http.StatusForbidden, errInvalidRequest("project binding changed"))
		return
	}
	cmd := projectPeerCommand{Target: peer.ID, Account: id.UserID, Root: root, Action: action, Ref: ref}
	// Only the configured primary can currently attest an originating caller.
	if !h.NodeRole.IsController() {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("verified project operation unavailable"))
		return
	}
	receipt, err := projectPeerIssue(h, cmd)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("project receipt unavailable"))
		return
	}
	cmd.Receipt = receipt
	data, err := json.Marshal(cmd)
	if err != nil {
		respondError(w, 400, errInvalidRequest("invalid project command"))
		return
	}
	resp, err := h.AgentRouter.PostControllerProjectPeer(r.Context(), peer, id.UserID, data, map[string]string{dispatchNodeTokenHeader: h.DispatchNodeToken, lifecycleOriginNodeHeaderName: from})
	h.writeAgentResponse(w, resp, err)
}

// A fleet token is insufficient on its own: the target must consume the
// controller-issued receipt over its configured controller connection.
func (h *HTTPHandler) handleProjectPeerCommand(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	local := lifecycleExecutionInstance(h)
	if h.NodeRole.IsController() || local == "" || h.AgentRouter == nil || h.ProjectPeerStatusRecheck == nil || !h.lifecycleNodeTokenOK(r) || !h.projectOriginAllowed(r) {
		respondError(w, http.StatusForbidden, errInvalidRequest("verified project peer required"))
		return
	}
	var cmd projectPeerCommand
	if !decodeProjectCommand(w, r, &cmd) {
		return
	}
	if cmd.Action != agentgw.ActionProjectRouterStatus || cmd.Receipt == "" || cmd.Target != local || cmd.Root == "" || strings.TrimSpace(cmd.Root) != cmd.Root || h.AppContext == nil || cmd.Account == "" || cmd.Account != h.AppContext.RuntimeUserID() || len(r.URL.Query()["user"]) != 1 || r.URL.Query().Get("user") != cmd.Account {
		respondError(w, http.StatusForbidden, errInvalidRequest("verified project peer required"))
		return
	}
	body, err := json.Marshal(cmd)
	if err != nil {
		respondError(w, http.StatusForbidden, errInvalidRequest("invalid receipt"))
		return
	}
	result, err := h.AgentRouter.CheckProjectReceipt(r.Context(), cmd.Account, body, map[string]string{dispatchNodeTokenHeader: h.DispatchNodeToken})
	if err != nil || result.StatusCode != http.StatusNoContent {
		respondError(w, http.StatusForbidden, errInvalidRequest("invalid project receipt"))
		return
	}
	if cmd.Ref.NodeID != local || cmd.Ref.RootID != cmd.Root || cmd.Ref.ProjectID == "" || cmd.Ref.RootInstance == "" || cmd.Ref.Revision <= 0 || h.ProjectPeerStatusRecheck(r.Context(), cmd.Ref) != nil {
		respondError(w, http.StatusForbidden, errInvalidRequest("project binding or status is unavailable"))
		return
	}
	c := h.AppContext.ProjectPilotControl
	if c == nil || c.Workspace == nil {
		respondError(w, http.StatusConflict, errInvalidRequest("project workspace unavailable"))
		return
	}
	h.projectStatus(w, r, c, cmd.Root)
}
