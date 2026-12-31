package api

import (
	"bytes"
	"io"
	"net/http"
	"slices"
	"strings"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/mindfs"
)

// Never relay a caller-supplied path, origin, workflow or model.
type projectPeerMessage struct {
	Task    string `json:"task"`
	Body    string `json:"body"`
	Session string `json:"session"`
	Key     string `json:"key"`
}

func (cmd projectPeerCommand) validAction() bool {
	if cmd.Review != nil {
		return cmd.Message == nil && cmd.Read == nil && cmd.Write == nil && cmd.DocumentPath == "" && cmd.DocumentRequestID == "" && cmd.Action == agentgw.ActionProjectRouterStatus && cmd.Review.valid()
	}
	if cmd.DocumentPath != "" {
		return cmd.Message == nil && cmd.Read == nil && cmd.Write == nil && cmd.Action == agentgw.ActionProjectRouterStatus && (cmd.DocumentRequestID == "" || len(cmd.DocumentRequestID) == len("peer:")+64 && strings.HasPrefix(cmd.DocumentRequestID, "peer:"))
	}
	if cmd.DocumentRequestID != "" {
		return false
	}
	if m := cmd.Message; m != nil {
		return cmd.Action == agentgw.ActionTaskMessage && cmd.Read == nil && cmd.Write == nil &&
			m.Task != "" && !strings.ContainsAny(m.Task, "/\\?#%:.") && strings.TrimSpace(m.Body) != "" && m.Session != "" && m.Key != ""
	}
	return peerCommandAllowed(cmd.Action) && cmd.Write.Action() == string(cmd.Action) && (cmd.Read == nil || cmd.Write == nil)
}

func (h *HTTPHandler) sendChatProjectMessage(w http.ResponseWriter, r *http.Request, id agentgw.CallerIdentity, task string, body []byte, local bool) {
	q := r.URL.Query()
	key := r.Header.Get(requestIDHeader)
	if len(q["node"]) > 1 || len(q["user"]) > 1 || q.Has("user") && q.Get("user") != id.UserID || !validRequestID.MatchString(key) || len(r.Header.Values(requestIDHeader)) != 1 {
		respondError(w, 400, errInvalidRequest("one task message target and request ID required"))
		return
	}
	for name := range q {
		if name != "node" && name != "user" {
			respondError(w, 400, errInvalidRequest("unexpected message parameter"))
			return
		}
	}
	var in struct {
		Root string `json:"root_id"`
		Body string `json:"body"`
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	if !decodeProjectCommand(w, r, &in) {
		return
	}
	if in.Root == "" || in.Root != strings.TrimSpace(in.Root) || task != strings.TrimSpace(task) {
		respondError(w, 400, errInvalidRequest("explicit project and task required"))
		return
	}
	if h.AppContext == nil || h.AppContext.RuntimeUserID() != id.UserID || h.ChatProjectMessage == nil || lifecycleForwarded(r) || !h.projectOriginAllowed(r) {
		respondError(w, 403, errInvalidRequest("managed project chat required"))
		return
	}
	peer := agentgw.Node{ID: h.NodeID}
	from := h.sessionLinkNode()
	if !local {
		if !h.NodeRole.IsController() || !h.DispatchRemoteEnabled || h.DispatchNodeToken == "" || h.AgentRouter == nil || from == "" {
			respondError(w, 403, errInvalidRequest("project relay unavailable"))
			return
		}
		var ok bool
		peer, ok = h.AgentRouter.SessionPeer(r.Context(), q.Get("node"))
		if !ok || peer.ID == from {
			respondError(w, 400, errInvalidRequest("unknown or ambiguous project peer"))
			return
		}
	}
	req, _ := h.localAgentActionRequest(r, agentgw.PolicyInput{Caller: id, Action: agentgw.ActionTaskMessage, TargetNode: peer.ID, TargetRootID: in.Root, TargetTaskID: task, TargetSessionKey: id.SessionKey})
	ref, ok := h.ChatProjectMessage(r.Context(), req)
	if !ok {
		respondError(w, 403, errInvalidRequest("inactive chat or project"))
		return
	}
	req.Target.ProjectRef = ref
	m := &projectPeerMessage{Task: task, Body: in.Body, Session: id.SessionKey, Key: peerIntakeKey(from, id.UserID, id.RootID, id.SessionKey, peer.ID, in.Root, task, key)}
	cmd := projectPeerCommand{Target: peer.ID, Account: id.UserID, Root: in.Root, Action: agentgw.ActionTaskMessage, Ref: ref, Message: m}
	if !cmd.validAction() {
		respondError(w, 400, errInvalidRequest("invalid task message"))
		return
	}
	if local {
		h.serveChatProjectMessage(w, r, cmd)
		return
	}
	h.postProjectCommand(w, r, cmd, req, peer, from)
}

// Observe never initializes a project, adopts a card, or changes a workflow.
func (h *HTTPHandler) serveChatProjectMessage(w http.ResponseWriter, r *http.Request, cmd projectPeerCommand) {
	ctx := r.Context()
	c, svc := h.AppContext.ProjectPilotControl, h.AppContext.Kanban
	denied := func() { respondError(w, 403, errInvalidRequest("project or managed task unavailable")) }
	if c == nil || c.Observe == nil || svc == nil || h.ProjectPeerStatusRecheck == nil || h.ChatNotRevoked == nil {
		denied()
		return
	}
	v, err := c.Observe(ctx, cmd.Root)
	ref, m := v.Main.Ref, cmd.Message
	if err != nil || !v.Enabled || !v.Active || !v.Ready || v.RootID != cmd.Root || v.Store == nil ||
		ref.RootID != cmd.Root || ref.NodeID != h.NodeID || ref.ProjectID == "" || ref.ProjectID != v.Main.ProjectID ||
		ref.RootInstance == "" || ref.Revision <= 0 || v.Main.ContextKey != mindfs.ProjectMainContextKey ||
		cmd.Ref != (controlsync.ProjectRef{}) && cmd.Ref != ref ||
		!slices.ContainsFunc(v.ManagedTasks, func(t ProjectTaskSummary) bool { return t.TaskID == m.Task }) {
		denied()
		return
	}
	task, err := v.Store.GetTask(ctx, m.Task)
	if err != nil || task.RootID != cmd.Root || task.ArchivedAt != "" ||
		!h.ChatNotRevoked(ref, cmd.Account, m.Session, m.Task) || h.ProjectPeerStatusRecheck(ctx, ref) != nil {
		denied()
		return
	}
	activity, err := svc.ActivityServiceForRoot(cmd.Root)
	if err != nil {
		respondTaskMessageError(w, err)
		return
	}
	msg, queued, err := activity.PostTaskMessage(ctx, mindfs.TaskMessageInput{RootID: cmd.Root, TaskID: m.Task, Body: m.Body, ClientMessageID: m.Key, Source: "managed-chat"})
	if err != nil {
		respondTaskMessageError(w, err)
		return
	}
	respondJSON(w, 200, map[string]any{"message": msg, "queued": queued, "project_id": ref.ProjectID})
}
