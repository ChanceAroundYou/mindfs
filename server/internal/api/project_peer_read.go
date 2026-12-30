package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
)

// Read views are data, never a path or method supplied to a generic proxy.
// The controller binds the entire selection to a one-use project receipt.
type projectPeerRead struct {
	View    string     `json:"view"`
	Task    string     `json:"task,omitempty"`
	Filters url.Values `json:"filters,omitempty"`
}

func taskPeerView(suffix string) *projectPeerRead {
	if suffix == "" {
		return &projectPeerRead{View: "list"}
	}
	parts := strings.SplitN(strings.TrimPrefix(suffix, "/"), "/", 2)
	id := parts[0]
	if id == "" || id == "overview" || strings.ContainsAny(id, "?#%\\.") {
		return nil
	}
	if len(parts) == 1 {
		return &projectPeerRead{View: "detail", Task: id}
	}
	switch parts[1] {
	case "runflow/nodes":
		return &projectPeerRead{View: "runs", Task: id}
	case "router-decisions":
		return &projectPeerRead{View: "decisions", Task: id}
	}
	return nil
}

func (h *HTTPHandler) chatReadRequest(r *http.Request, id agentgw.CallerIdentity, node, root string) actionclass.Request {
	req, _ := h.localAgentActionRequest(r, agentgw.PolicyInput{Caller: id, Action: agentgw.ActionProjectRouterStatus, TargetNode: node, TargetRootID: root, TargetSessionKey: id.SessionKey})
	return req
}

func (h *HTTPHandler) forwardChatRead(w http.ResponseWriter, r *http.Request, id agentgw.CallerIdentity, read *projectPeerRead) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	root := q.Get("root")
	if err != nil || len(q["node"]) != 1 || len(q["root"]) != 1 || root == "" || strings.TrimSpace(root) != root ||
		q.Has("root_id") || q.Has("node_id") || q.Has("task") || len(q["user"]) > 1 || q.Has("user") && q.Get("user") != id.UserID {
		respondError(w, http.StatusBadRequest, errInvalidRequest("one project target required"))
		return
	}
	if r.Method != http.MethodGet || !h.NodeRole.IsController() || !h.DispatchRemoteEnabled ||
		h.DispatchNodeToken == "" || h.AgentRouter == nil || h.AppContext == nil || h.AppContext.RuntimeUserID() != id.UserID ||
		h.LocalAgentAuthority == nil || h.TargetExecutionRecheck == nil || lifecycleForwarded(r) || !h.projectOriginAllowed(r) {
		respondError(w, 403, errInvalidRequest("managed controller project read required"))
		return
	}
	peer, ok := h.AgentRouter.SessionPeer(r.Context(), q.Get("node"))
	if !ok || peer.ID == h.sessionLinkNode() {
		respondError(w, 400, errInvalidRequest("unknown or ambiguous project peer"))
		return
	}
	req := h.chatReadRequest(r, id, peer.ID, root)
	ref, ok := h.ChatProjectRead(r.Context(), req)
	if !ok {
		respondError(w, 403, errInvalidRequest("inactive chat or project"))
		return
	}
	read.Filters = url.Values{}
	for _, key := range []string{"task_number", "task_id", "limit", "archived", "status", "before", "after"} {
		if q.Has(key) {
			read.Filters.Set(key, q.Get(key))
		}
	}
	cmd := projectPeerCommand{Target: peer.ID, Account: id.UserID, Root: root, Action: agentgw.ActionProjectRouterStatus, Ref: ref, Read: read}
	req.Target.ProjectRef = ref
	h.postProjectCommand(w, r, cmd, req, peer, h.sessionLinkNode())
}

func (h *HTTPHandler) serveChatRead(w http.ResponseWriter, r *http.Request, cmd projectPeerCommand) {
	if h.AppContext.Kanban == nil || h.ProjectRefs == nil || cmd.Write != nil || cmd.Action != agentgw.ActionProjectRouterStatus {
		respondError(w, 403, errInvalidRequest("read-only project request required"))
		return
	}
	ref, err := h.ProjectRefs.ResolveProjectRef(h.NodeID, cmd.Root)
	if err != nil || ref.ProjectID == "" || ref.RootInstance == "" || ref.Revision <= 0 || ref.RootID != cmd.Root || ref.NodeID != h.NodeID ||
		cmd.Ref != (controlsync.ProjectRef{}) && cmd.Ref != ref || h.ProjectPeerStatusRecheck(r.Context(), ref) != nil {
		respondError(w, 403, errInvalidRequest("project binding or status is unavailable"))
		return
	}
	read := cmd.Read
	q := read.Filters
	if q == nil {
		q = url.Values{}
	}
	q.Set("root", cmd.Root)
	q.Set("root_id", cmd.Root)
	route := chi.NewRouteContext()
	route.URLParams.Add("id", read.Task)
	req := r.Clone(context.WithValue(r.Context(), chi.RouteCtxKey, route))
	req.Method = http.MethodGet
	req.URL.RawQuery = q.Encode()
	switch read.View {
	case "status":
		c := h.AppContext.ProjectPilotControl
		if c == nil || c.Workspace == nil {
			respondError(w, 409, errInvalidRequest("project workspace unavailable"))
			return
		}
		h.projectStatus(w, req, c, cmd.Root)
	case "list":
		h.handleKanbanTasksList(w, req)
	case "detail":
		h.serveLocalAgentTaskDetail(w, req, agentgw.CallerIdentity{Role: agentgw.RoleChat, UserID: cmd.Account, RootID: cmd.Root}, "", true, read.Task)
	case "runs":
		h.handleTaskRunflowNodesGet(w, req)
	case "decisions":
		h.handleTaskRouterDecisions(w, req)
	default:
		respondError(w, 400, errInvalidRequest("unknown read view"))
	}
}
