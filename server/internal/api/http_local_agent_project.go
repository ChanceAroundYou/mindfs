package api

import (
	"context"
	"encoding/json"
	"io"
	"log"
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
		if q.Get("node") == "" || len(q["node"]) != 1 || strings.HasSuffix(r.URL.Path, "/task-preflight") {
			respondError(w, 400, errInvalidRequest("invalid project target"))
			return nil, "", false
		}
		if !localAgentIsLocalTarget(h, q.Get("node")) {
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
	v, err := c.Workspace(r.Context(), root)
	if err != nil || v.RootID != root {
		respondError(w, 409, errInvalidRequest("project workspace unavailable"))
		return
	}
	status := map[string]any{
		"root_id": root, "project_id": v.ProjectID, "model": v.Model, "effort": v.Effort, "agents": h.AppContext.projectAgentOptions(),
		"enabled": v.Enabled, "ready": v.Ready, "active": v.Active, "state": v.State,
		"occupied": v.Busy, "pilot_task": v.Pilot, "pilots": v.Pilots, "task_control": c.Snapshot != nil,
		"read_generation": v.Access.Generation, "read_expires_at": v.Access.ReadExpiresAt, "read_reason": v.Access.ReadReason, "read_renewable": v.Access.ReadRenewable,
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
	if err != nil || v.RootID != root || h.selectWorkspaceRouter(ctx, c, v, cmd.Agent, cmd.Model, cmd.Effort) != nil {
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

// Renewal is operator initiated and scoped to the exact current project and generation.
func (h *HTTPHandler) handleLocalProjectRenew(w http.ResponseWriter, r *http.Request) {
	action := agentgw.ActionProjectRouterRenewRead
	if strings.HasSuffix(r.URL.Path, "/renew-task") {
		action = agentgw.ActionProjectRouterRenewTask
	}
	c, root, ok := h.localProject(w, r, action)
	if !ok {
		return
	}
	caller, ok := h.localAgentCaller(w, r)
	if !ok {
		return
	}
	if caller.Role != agentgw.RoleOperator {
		respondError(w, 403, errInvalidRequest("operator required"))
		return
	}
	var cmd struct {
		ProjectID  string `json:"project_id"`
		TaskID     string `json:"task_id"`
		Generation *int64 `json:"generation"`
	}
	if !decodeProjectCommand(w, r, &cmd) {
		return
	}
	if cmd.Generation == nil || *cmd.Generation <= 0 || strings.TrimSpace(cmd.ProjectID) == "" || cmd.ProjectID != strings.TrimSpace(cmd.ProjectID) || cmd.TaskID != strings.TrimSpace(cmd.TaskID) {
		respondError(w, 400, errInvalidRequest("project and generation required"))
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx := r.Context()
	v, err := c.Workspace(ctx, root)
	if err != nil || !v.Enabled || !v.Ready || v.ProjectID != cmd.ProjectID {
		respondError(w, 409, errInvalidRequest("project changed or unavailable"))
		return
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/renew-read"):
		if cmd.TaskID != "" || !v.Access.ReadRenewable || v.Access.Generation != *cmd.Generation || v.Access.IssueRead == nil {
			respondError(w, 409, errInvalidRequest("read mandate changed or cannot be renewed"))
			return
		}
		err = v.Access.IssueRead(ctx)
	case strings.HasSuffix(r.URL.Path, "/renew-task"):
		if cmd.TaskID == "" || !v.Active || c.Snapshot == nil {
			respondError(w, 409, errInvalidRequest("task renewal unavailable"))
			return
		}
		svc := h.AppContext.Kanban
		pre, e := svc.ProjectPilotPreflight(ctx, root, cmd.TaskID)
		if e != nil || !pre.PilotRenewable || pre.Generation != *cmd.Generation || svc.ApprovalCreator() == nil || svc.ApprovalUser() != h.AppContext.RuntimeUserID() {
			respondError(w, 409, errInvalidRequest("task pilot changed or cannot be renewed"))
			return
		}
		snapshot, e := c.Snapshot(ctx, pre)
		if e != nil || !snapshot.Active || !snapshot.AdapterReady {
			respondError(w, 409, errInvalidRequest("task pilot unavailable"))
			return
		}
		_, err = svc.BindProjectTask(ctx, root, cmd.TaskID, pre.Generation, svc.ApprovalUser())
	default:
		respondError(w, 400, errInvalidRequest("unknown renewal"))
		return
	}
	if err != nil {
		log.Printf("[project-control] action=%s actor=%q root=%q project=%q task=%q result=failed", action, caller.UserID, root, cmd.ProjectID, cmd.TaskID)
		respondError(w, 409, errInvalidRequest("renewal failed"))
		return
	}
	log.Printf("[project-control] action=%s actor=%q root=%q project=%q task=%q generation=%d result=success", action, caller.UserID, root, cmd.ProjectID, cmd.TaskID, *cmd.Generation)
	w.WriteHeader(http.StatusNoContent)
}

// Existing cards require an explicit, scoped preflight; this path never starts work.
func (h *HTTPHandler) localProjectTaskPreflight(ctx context.Context, c *PilotControl, root, project, task string) (ProjectWorkspace, kanban.ProjectPilotPreflight, bool, error) {
	v, err := c.Workspace(ctx, root)
	if err != nil || !v.Enabled || v.ProjectID != project || v.Store == nil {
		return v, kanban.ProjectPilotPreflight{}, false, errInvalidRequest("project changed or unavailable")
	}
	pre, err := h.AppContext.Kanban.ProjectPilotPreflight(ctx, root, task)
	if err != nil {
		return v, pre, false, err
	}
	card, err := v.Store.GetTask(ctx, task)
	if err != nil {
		return v, pre, false, err
	}
	state, err := v.Store.ProjectCutover().ResolveTask(ctx, root, task)
	if err != nil {
		return v, pre, false, err
	}
	matching := pre.BindingState == kanban.ProjectPilotBindingNone || (pre.BindingState == kanban.ProjectPilotBindingBound && state.Binding.Ref == v.Main.Ref && state.Binding.OwnerID == v.Main.OwnerID)
	ready := matching && v.Ready && v.Active && card.Status == kanban.StatusPending && card.ArchivedAt == "" && card.RunflowID == "" && !pre.ExplicitPilot && pre.UnresolvedClaims == 0 && (pre.Owner == kanban.ProjectCutoverSideLegacy || (pre.Owner == kanban.ProjectCutoverSideProject && !pre.Frozen))
	return v, pre, ready, nil
}

func (h *HTTPHandler) handleLocalProjectTaskPreflight(w http.ResponseWriter, r *http.Request) {
	c, root, ok := h.localProject(w, r, agentgw.ActionProjectRouterStatus)
	if !ok {
		return
	}
	q := r.URL.Query()
	project, task := q.Get("project"), q.Get("task")
	if len(q["project"]) != 1 || len(q["task"]) != 1 || project == "" || task == "" || project != strings.TrimSpace(project) || task != strings.TrimSpace(task) {
		respondError(w, 400, errInvalidRequest("project and task required"))
		return
	}
	_, pre, ready, err := h.localProjectTaskPreflight(r.Context(), c, root, project, task)
	if err != nil {
		respondError(w, 409, errInvalidRequest("project or task unavailable"))
		return
	}
	state := map[string]any{
		"root_id": root, "project_id": project, "task_id": task,
		"binding_state": pre.BindingState, "owner": pre.Owner, "phase": pre.Phase, "generation": pre.Generation,
		"unresolved_claims": pre.UnresolvedClaims, "pilot_registered": pre.ExplicitPilot,
		"pilot_reason": pre.Pilot.Reason, "reason": pre.Reason, "can_takeover": ready,
		"pilot_expired": pre.PilotExpired, "pilot_renewable": pre.PilotRenewable, "pilot_eligible": pre.Pilot.Eligible,
		"action_authorization_required": pre.ActionAuthorizationRequired, "frozen": pre.Frozen,
	}
	if !pre.PilotExpiresAt.IsZero() {
		state["pilot_expires_at"] = pre.PilotExpiresAt
	}
	respondJSON(w, 200, state)
}

func (h *HTTPHandler) handleLocalProjectTakeover(w http.ResponseWriter, r *http.Request) {
	c, root, ok := h.localProject(w, r, agentgw.ActionProjectRouterTakeover)
	if !ok {
		return
	}
	caller, ok := h.localAgentCaller(w, r)
	if !ok {
		return
	}
	if caller.Role != agentgw.RoleOperator {
		respondError(w, 403, errInvalidRequest("operator required"))
		return
	}
	var cmd struct {
		ProjectID  string `json:"project_id"`
		TaskID     string `json:"task_id"`
		Binding    string `json:"binding_state"`
		Generation *int64 `json:"generation"`
	}
	if !decodeProjectCommand(w, r, &cmd) {
		return
	}
	if cmd.Generation == nil || *cmd.Generation < 0 || cmd.ProjectID == "" || cmd.TaskID == "" || cmd.ProjectID != strings.TrimSpace(cmd.ProjectID) || cmd.TaskID != strings.TrimSpace(cmd.TaskID) || (cmd.Binding != kanban.ProjectPilotBindingNone && cmd.Binding != kanban.ProjectPilotBindingBound) {
		respondError(w, 400, errInvalidRequest("project, task, binding and generation required"))
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx := r.Context()
	svc := h.AppContext.Kanban
	v, pre, ready, err := h.localProjectTaskPreflight(ctx, c, root, cmd.ProjectID, cmd.TaskID)
	if err != nil || !ready || pre.Generation != *cmd.Generation || pre.BindingState != cmd.Binding || svc.ApprovalUser() != h.AppContext.RuntimeUserID() {
		respondError(w, 409, errInvalidRequest("task changed or cannot be taken over"))
		return
	}
	if pre.BindingState == kanban.ProjectPilotBindingNone {
		_, err = svc.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{RootID: root, Ref: v.Main.Ref, OwnerID: v.Main.OwnerID, ContextKey: kanban.ProjectTaskContextKey(cmd.TaskID)})
	}
	if err == nil && pre.Owner == kanban.ProjectCutoverSideLegacy {
		if !pre.Frozen {
			pre, err = svc.ProjectPilotFreezeTask(ctx, root, cmd.TaskID, pre.Generation)
		}
		if err == nil {
			pre, err = svc.ProjectPilotSwitchToProjectTask(ctx, root, cmd.TaskID, pre.Generation)
		}
	}
	if err == nil {
		_, err = svc.BindProjectTask(ctx, root, cmd.TaskID, pre.Generation, svc.ApprovalUser())
	}
	if err != nil {
		log.Printf("[project-control] action=%s actor=%q root=%q project=%q task=%q generation=%d result=incomplete", agentgw.ActionProjectRouterTakeover, caller.UserID, root, cmd.ProjectID, cmd.TaskID, *cmd.Generation)
		respondError(w, 409, errInvalidRequest("takeover incomplete; inspect task preflight"))
		return
	}
	log.Printf("[project-control] action=%s actor=%q root=%q project=%q task=%q generation=%d result=success", agentgw.ActionProjectRouterTakeover, caller.UserID, root, cmd.ProjectID, cmd.TaskID, *cmd.Generation)
	w.WriteHeader(http.StatusNoContent)
}

func projectDialogSummary(m kanban.WorkspaceExchange) map[string]any {
	return map[string]any{"state": m.State, "seq": m.Sequence, "phase": m.Phase, "failure_code": m.FailureCode, "at": m.At, "started_at": m.StartedAt, "answered_at": m.AnsweredAt}
}
