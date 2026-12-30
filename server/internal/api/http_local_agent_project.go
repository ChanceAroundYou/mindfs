package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
)

// 本机与跨节点使用相同的精简项目视图。避免泄漏聊天历史、内部快照、供应商设置或其他账户的项目状态。
func (h *HTTPHandler) localProject(w http.ResponseWriter, r *http.Request, action agentgw.ActionKind) (*PilotControl, string, bool) {
	id, ok := h.localAgentCaller(w, r)
	if !ok {
		return nil, "", false
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	root := q.Get("root")
	if err != nil || len(q["root"]) != 1 || root == "" || strings.TrimSpace(root) != root || q.Has("node_id") || q.Has("root_id") || len(q["user"]) > 1 {
		respondError(w, 400, errInvalidRequest("one local project root required"))
		return nil, "", false
	}
	app := h.AppContext
	operator := id.Role == agentgw.RoleOperator
	chat := id.Role == agentgw.RoleChat && (id.RootID == root || (q.Has("node") && q.Get("node") != "" && peerCommandAllowed(action))) && id.SessionKey != "" && id.TaskID == ""
	if app == nil || app.Kanban == nil || id.UserID == "" || id.UserID != app.RuntimeUserID() || q.Has("user") && q.Get("user") != id.UserID || (!chat && !operator) || lifecycleForwarded(r) || !h.projectOriginAllowed(r) {
		respondError(w, 403, errInvalidRequest("local project owner required"))
		return nil, "", false
	}
	if q.Has("node") {
		if q.Get("node") == "" || len(q["node"]) != 1 {
			respondError(w, 400, errInvalidRequest("invalid project target"))
			return nil, "", false
		}
		if !localAgentIsLocalTarget(h, q.Get("node")) {
			if _, managed := sessionCaller(r); managed && chat && h.ChatProjectRead != nil && action == agentgw.ActionProjectRouterStatus && h.NodeRole.IsController() {
				h.forwardChatRead(w, r, id, &projectPeerRead{View: "status"})
				return nil, "", false
			}
			h.forwardProjectCommand(w, r, id, action, q)
			return nil, "", false
		}
		if !operator && id.RootID != root {
			respondError(w, 403, errInvalidRequest("project root mismatch"))
			return nil, "", false
		}
	}
	c := app.ProjectPilotControl
	if c == nil || c.Workspace == nil {
		respondError(w, 409, errInvalidRequest("project workspace unavailable"))
		return nil, "", false
	}
	if _, managed := sessionCaller(r); managed && chat && h.ChatProjectRead != nil && action == agentgw.ActionProjectRouterStatus {
		if _, ok := h.ChatProjectRead(r.Context(), h.chatReadRequest(r, id, h.NodeID, root)); !ok {
			respondError(w, 403, errInvalidRequest("inactive chat or project"))
			return nil, "", false
		}
		w.Header().Set("Cache-Control", "no-store")
		return c, root, true
	}
	// Project refs use the stable node ID. Canonicalize the authenticated
	// local caller only after peer forwarding and root checks.
	if id.NodeName != "" && id.NodeName == h.NodeName && h.NodeID != "" {
		id.NodeName = h.NodeID
	}
	pin := agentgw.PolicyInput{Caller: id, Action: action, TargetRootID: root, TargetSessionKey: id.SessionKey, Reason: q.Get("reason")}
	if _, ok := h.enforceLocalAgentPolicy(w, r, pin, string(action), map[string]any{"root_id": root}); !ok {
		return nil, "", false
	}
	w.Header().Set("Cache-Control", "no-store")
	return c, root, true
}

func (h *HTTPHandler) handleLocalProjectStatus(w http.ResponseWriter, r *http.Request) {
	c, root, ok := h.localProject(w, r, agentgw.ActionProjectRouterStatus)
	if !ok {
		return
	}
	h.projectStatus(w, r, c, root)
}

func (h *HTTPHandler) projectStatus(w http.ResponseWriter, r *http.Request, c *PilotControl, root string) {
	observe := c.Observe
	if observe == nil {
		observe = c.Workspace
	}
	v, err := observe(r.Context(), root)
	if err != nil || v.RootID != root {
		respondError(w, 409, errInvalidRequest("project workspace unavailable"))
		return
	}
	status := map[string]any{
		"root_id": root, "project_id": v.ProjectID, "model": v.Model, "effort": v.Effort, "agents": h.AppContext.projectAgentOptions(),
		"enabled": v.Enabled, "ready": v.Ready, "active": v.Active, "state": v.State,
		"managed_tasks": v.ManagedTasks, "task_control": c.Snapshot != nil && v.Active,
	}
	// No text, attachments, tool arguments or raw model errors in CLI diagnostics.
	if v.Main.RootID == root && v.Main.ProjectID == v.ProjectID && v.Main.SessionKey != "" && h.AppContext.Kanban != nil {
		if page, err := h.AppContext.Kanban.WorkspaceChatPage(r.Context(), v.Main, 0); err == nil {
			status["reply_pending"] = page.ReplyPending
			status["internal_turn"] = page.InternalTurn
			if n := len(page.Messages); n > 0 {
				m := page.Messages[n-1]
				status["last_dialog"] = projectDialogSummary(m)
			}
		}
	}
	respondJSON(w, 200, status)
}

func decodeProjectCommand(w http.ResponseWriter, r *http.Request, out any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, localMaxBody))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil || d.Decode(new(any)) != io.EOF {
		respondError(w, 400, errInvalidRequest("invalid project command"))
		return false
	}
	return true
}

func (h *HTTPHandler) handleLocalProjectSelect(w http.ResponseWriter, r *http.Request) {
	c, root, ok := h.localProject(w, r, agentgw.ActionProjectRouterSelect)
	if !ok {
		return
	}
	h.projectSelect(w, r, c, root)
}

func (h *HTTPHandler) projectSelect(w http.ResponseWriter, r *http.Request, c *PilotControl, root string) {
	var cmd struct {
		Agent  string  `json:"agent"`
		Model  string  `json:"model"`
		Effort *string `json:"effort"`
	}
	if !decodeProjectCommand(w, r, &cmd) {
		return
	}
	if strings.TrimSpace(cmd.Model) == "" || cmd.Agent == "" {
		respondError(w, 400, errInvalidRequest("agent and model required"))
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx := r.Context()
	v, err := c.Workspace(ctx, root)
	if err != nil || v.RootID != root || h.selectWorkspaceRouter(ctx, c, v, cmd.Agent, cmd.Model, cmd.Effort, nil) != nil {
		respondError(w, 409, errInvalidRequest("project or model unavailable, or project turn active"))
		return
	}
	respondJSON(w, 200, map[string]string{"root_id": root, "agent": cmd.Agent, "model": cmd.Model})
}

func (h *HTTPHandler) handleLocalProjectTask(w http.ResponseWriter, r *http.Request) {
	_, root, ok := h.localProject(w, r, agentgw.ActionProjectRouterCreate)
	if !ok {
		return
	}
	h.projectCreate(w, r, root)
}

func (h *HTTPHandler) projectCreate(w http.ResponseWriter, r *http.Request, root string) {
	var cmd struct {
		Input    string `json:"input"`
		Name     string `json:"name"`
		Worktree bool   `json:"create_worktree"`
	}
	if !decodeProjectCommand(w, r, &cmd) {
		return
	}
	if strings.TrimSpace(cmd.Input) == "" {
		respondError(w, 400, errInvalidRequest("task input required"))
		return
	}
	in := kanban.CreateTaskInput{RootID: root, Input: cmd.Input, Name: cmd.Name, CreateWorktree: cmd.Worktree, Wake: taskWakeTarget(r, root)}
	if !h.createBoundWorkspaceTask(w, r, in, true) {
		respondError(w, 409, errInvalidRequest("Project Router unavailable; no task created"))
	}
}

func projectDialogSummary(m kanban.WorkspaceExchange) map[string]any {
	return map[string]any{"state": m.State, "seq": m.Sequence, "phase": m.Phase, "failure_code": m.FailureCode, "at": m.At, "started_at": m.StartedAt, "answered_at": m.AnsweredAt}
}
