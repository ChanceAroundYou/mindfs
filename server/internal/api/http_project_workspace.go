package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"mindfs/server/internal/mindfs"
)

type ProjectTaskSummary struct {
	Review *mindfs.ProjectReviewSummary `json:"review,omitempty"`
	TaskID string                       `json:"task_id"`
}

type ProjectWorkspace struct {
	Tools map[string][]projectToolCall `json:"tools,omitempty"`
	mindfs.ProjectPlan
	mindfs.WorkspacePage
	Activity string `json:"activity,omitempty"`

	Agents       []projectAgentOption  `json:"agents"`
	RootID       string                `json:"root_id"`
	ProjectID    string                `json:"project_id,omitempty"`
	Token        string                `json:"token"`
	Enabled      bool                  `json:"enabled"`
	Active       bool                  `json:"active"`
	Ready        bool                  `json:"ready"`
	ManagedTasks []ProjectTaskSummary  `json:"managed_tasks"`
	State        string                `json:"state"`
	Status       *projectSessionStatus `json:"session_status,omitempty"`
	SessionKey   string                `json:"session_key,omitempty"`
	Model        string                `json:"model"`
	Effort       string                `json:"effort"`
	FastService  string                `json:"fast_service,omitempty"`
	Main         mindfs.ProjectContext `json:"-"`
	Store        *mindfs.TaskStore     `json:"-"`
	Access       PilotSnapshot         `json:"-"`
}

type workspaceInput struct {
	MessageID string `json:"message_id"`

	Effort      *string `json:"effort"`
	FastService *string `json:"fast_service"`
	Agent       string  `json:"agent"`
	Model       string  `json:"model"`
	Token       string  `json:"token"`
	Action      string  `json:"action"`
	Body        string  `json:"body"`
	ID          string  `json:"request_id"`
}

func (h *HTTPHandler) handleProjectWorkspace(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	c := h.AppContext.ProjectPilotControl
	// Use the same origin policy as regular chat. Task controls have their own checks.
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && r.Header.Get("Sec-Fetch-Site") != "same-origin" && !corsOriginAllowed(h.AppContext.GetPreferences(), origin) {
		respondJSON(w, 403, map[string]string{"code": "project_origin", "error": "project origin not allowed"})
		return
	}
	if c == nil || c.Workspace == nil || lifecycleForwarded(r) {
		respondJSON(w, 403, map[string]string{"code": "project_account", "error": "project workspace required"})
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	root := q.Get("root_id")
	if err != nil || len(q["root_id"]) != 1 || root == "" || strings.TrimSpace(root) != root || q.Has("node_id") || q.Has("node") || q.Has("root") || len(q["user"]) > 1 {
		respondError(w, 400, errInvalidRequest("invalid project"))
		return
	}
	ctx := r.Context()
	var cmd workspaceInput
	if r.Method == http.MethodPost {
		ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
		dec.DisallowUnknownFields()
		if ct != "application/json" || dec.Decode(&cmd) != nil || dec.Decode(&struct{}{}) != io.EOF || cmd.Token == "" {
			respondError(w, 400, errInvalidRequest("invalid request"))
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
	}
	v, err := c.Workspace(ctx, root)
	if err != nil {
		respondJSON(w, 403, map[string]string{"code": "project_binding", "error": "project unavailable"})
		return
	}
	svc := h.AppContext.Kanban
	if r.Method == http.MethodGet {
		v.Agents = h.AppContext.projectAgentOptions()
		if v.Enabled {
			if v.Store != nil && len(v.ManagedTasks) > 0 {
				ids := make([]string, len(v.ManagedTasks))
				for i, pilot := range v.ManagedTasks {
					ids[i] = pilot.TaskID
				}
				reviews := v.Store.ProjectReviewSummaries(ctx, ids)
				for i, id := range ids {
					v.ManagedTasks[i].Review = reviews[id]
				}
			}
			v.SessionKey = v.Main.SessionKey
			before := int64(0)
			if q.Has("before") {
				before, err = strconv.ParseInt(q.Get("before"), 10, 64)
				if err != nil || before <= 0 {
					respondError(w, 400, errInvalidRequest("invalid cursor"))
					return
				}
			}
			if before == 0 {
				v.Status = h.AppContext.projectSessionStatus(ctx, v.Main)
			}
			v.WorkspacePage, err = svc.WorkspaceChatPage(ctx, v.Main, before)
			if err != nil {
				respondError(w, 503, errInvalidRequest("history unavailable"))
				return
			}
		}
		v.Activity = svc.WorkspaceActivity(v.Main, v.StopMessageID)
		v.Tools = h.AppContext.projectTools.snapshot(v.Main, v.Messages, svc)
		if q.Has("since") && !q.Has("before") {
			writeWorkspaceDelta(w, v, q.Get("since"))
			return
		}
		respondJSON(w, 200, v)
		return
	}
	conflict := func() { respondError(w, 409, errInvalidRequest("project changed or unavailable")) }
	if cmd.Token != v.Token || (!v.Enabled && cmd.Action != "initialize" && cmd.Action != "message" && cmd.Action != "select_agent") {
		conflict()
		return
	}
	switch cmd.Action {
	case "stop":
		err = svc.StopProjectDialog(ctx, v.Main, cmd.MessageID)
	case "select_agent":
		err = h.selectWorkspaceRouter(ctx, c, v, cmd.Agent, cmd.Model, cmd.Effort, cmd.FastService)
	case "initialize":
		if v.Enabled || v.Access.Initialize == nil {
			conflict()
			return
		}
		err = v.Access.Initialize(ctx)
	case "message":
		body := cmd.Body
		if strings.TrimSpace(body) == "" || strings.TrimSpace(cmd.ID) == "" || len(cmd.ID) > 100 {
			conflict()
			return
		}
		v, err = c.prepareWorkspace(ctx, v)
		if err != nil {
			conflict()
			return
		}
		var posted mindfs.ProjectDialogMessage
		posted, _, err = svc.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{RootID: root, Ref: v.Main.Ref, ContextKey: v.Main.ContextKey, OwnerID: v.Main.OwnerID, Origin: mindfs.ProjectDialogOriginUser, Timeline: "project-main", Source: "workspace", ClientMessageID: "workspace-" + cmd.ID, Body: body})
		if err == nil {
			w.Header().Set("X-Project-Message-ID", posted.ID)
		}
	default:
		respondError(w, 400, errInvalidRequest("unknown action"))
		return
	}
	if err != nil {
		conflict()
		return
	}
	w.WriteHeader(204)
}

// Web 由快照令牌核对旧视图，CLI 在同一把锁内读取当前权威项目后调用。
func (h *HTTPHandler) selectWorkspaceRouter(ctx context.Context, c *PilotControl, v ProjectWorkspace, agent, model string, effort, fast *string) error {
	denied := errInvalidRequest("project selection unavailable")
	options := h.AppContext.projectAgentOptions()
	if !validProjectSelection(options, agent, model, effort) || !validProjectFastService(options, agent, fast) {
		return denied
	}
	if !v.Enabled {
		if v.Access.Initialize == nil || v.Access.Initialize(ctx) != nil {
			return denied
		}
		next, err := c.Workspace(ctx, v.RootID)
		if err != nil || !next.Enabled || next.RootID != v.RootID {
			return denied
		}
		v = next
	}
	return h.AppContext.Kanban.SelectProjectRouterSettings(ctx, v.Main, agent, model, effort, fast)
}

// Web 支持未选项目时沿用原流程。CLI 显式接管调用方必须将 false 作为失败处理。
// Explicit workflows retain their existing dispatch semantics.
func (h *HTTPHandler) createWorkspaceTask(w http.ResponseWriter, r *http.Request, in mindfs.CreateTaskInput, explicit bool) bool {
	if lifecycleForwarded(r) {
		return false
	}
	return h.createBoundWorkspaceTask(w, r, in, explicit)
}

// Called after verifying a direct origin or the authenticated project peer.
func (h *HTTPHandler) createBoundWorkspaceTask(w http.ResponseWriter, r *http.Request, in mindfs.CreateTaskInput, explicit bool) bool {
	c := h.AppContext.ProjectPilotControl
	specifiedWorkflow := in.WorkflowChoice == mindfs.CommentWorkflowChoiceSpecified
	unsupported := !specifiedWorkflow && (in.WorkflowVersionID != "" || in.WorkflowChoice != "" && in.WorkflowChoice != mindfs.CommentWorkflowChoiceEmpty && in.WorkflowChoice != mindfs.CommentWorkflowChoiceDisabled)
	if c == nil || c.Workspace == nil || unsupported || strings.TrimSpace(in.Input) == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx := r.Context()
	v, err := c.Workspace(ctx, in.RootID)
	if err != nil {
		respondError(w, 409, errInvalidRequest("project workspace unavailable"))
		return true
	}
	if !v.Enabled && !explicit {
		return false
	}
	if !v.Enabled && c.Snapshot == nil {
		return false
	}
	if !h.projectOriginAllowed(r) {
		respondError(w, 403, errInvalidRequest("project origin not allowed"))
		return true
	}
	// Only explicit initialization of an unconfigured project may prepare it.
	// Keep the bound card if the workspace cannot dispatch yet.
	if !v.Enabled {
		v, err = c.prepareWorkspace(ctx, v)
		if err != nil {
			respondError(w, 409, errInvalidRequest("Project Router unavailable"))
			return true
		}
	}
	svc := h.AppContext.Kanban
	ready := v.Ready && v.Active && c.Snapshot != nil && svc.ApprovalUser() == h.AppContext.RuntimeUserID()
	if specifiedWorkflow {
		version, resolveErr := svc.ResolveProjectSelectedWorkflow(ctx, in.RootID, in.WorkflowVersionID)
		if resolveErr != nil {
			respondError(w, 400, resolveErr)
			return true
		}
		in.WorkflowVersionID = version.Version
		in.ProjectWorkflowSnapshot = &version
	}
	detail, err := svc.CreateBoundProjectTask(ctx, in, v.Main)
	if err != nil {
		if detail.Task.ID == "" {
			respondError(w, 400, err)
			return true
		}
		_ = svc.SyncBoundProjectTaskIndex(ctx, v.Main, detail.Task.ID)
		h.broadcastTaskUpdated(in.RootID, detail)
		respondJSON(w, 200, struct {
			mindfs.TaskDetail
			Pending bool `json:"project_handoff_pending"`
		}{detail, true})
		return true
	}
	// After creation keep the original task even on partial failure. Never silently
	// dispatch to legacy or return a retryable creation error for an existing card.
	if ready {
		err = c.takeNewTask(ctx, svc, v, detail.Task.ID, in)
	} else if err = svc.SyncBoundProjectTaskIndex(ctx, v.Main, detail.Task.ID); err == nil {
		err = errInvalidRequest("workspace unavailable for dispatch")
	}
	if err != nil {
		h.broadcastTaskUpdated(in.RootID, detail)
		respondJSON(w, 200, struct {
			mindfs.TaskDetail
			Pending bool `json:"project_handoff_pending"`
		}{detail, true})
		return true
	}
	detail.Task.ProjectManaged = true
	detail.Task.ProjectID = v.Main.ProjectID
	h.broadcastTaskUpdated(in.RootID, detail)
	respondJSON(w, 200, h.withTaskWake(r, detail))
	return true
}

func (c *PilotControl) takeNewTask(ctx context.Context, svc *mindfs.Service, v ProjectWorkspace, id string, in mindfs.CreateTaskInput) error {
	root := v.RootID
	err := svc.SyncBoundProjectTaskIndex(ctx, v.Main, id)
	if err != nil {
		return err
	}
	binding, err := svc.ProjectTaskRoute(ctx, root, id)
	if err != nil {
		return err
	}
	if !binding.Eligible {
		return errInvalidRequest("project task unavailable")
	}
	if in.StartImmediately != nil && !*in.StartImmediately {
		return nil
	}
	if in.ProjectQueueRequired() {
		_, err := svc.RunNow(ctx, mindfs.MoveInput{RootID: root, TaskID: id})
		return err
	}
	access, err := c.Snapshot(ctx, binding)
	if err != nil {
		return err
	}
	selection, _ := json.Marshal(map[string]string{"agent": in.Agent, "model": in.Model, "effort": in.Effort, "fast_service": in.FastService, "mode": in.Mode})
	proposal := in.Input
	if split, ok := mindfs.ProjectTaskSplitFromContext(ctx); ok && split.Goal != "" {
		proposal += "\n\n本项交付范围（项目负责人拆分）\n" + split.Goal
	}
	instruction := proposal + "\n执行配置（空值沿用默认） " + string(selection)
	exists, err := svc.ProjectTaskIntakeProposalExists(ctx, v.Main, id, instruction)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	if access.Propose == nil {
		return errInvalidRequest("proposal unavailable")
	}
	return access.Propose(ctx, instruction)
}

// prepareWorkspace runs only during an explicit user send/create, under c.mu.
// Reading or sending never overrides a revoked owner.
func (c *PilotControl) prepareWorkspace(ctx context.Context, v ProjectWorkspace) (ProjectWorkspace, error) {
	denied := errInvalidRequest("project unavailable")
	var err error
	if !v.Enabled {
		if v.Access.Initialize == nil {
			return v, denied
		}
		if err = v.Access.Initialize(ctx); err != nil {
			return v, err
		}
		v, err = c.Workspace(ctx, v.RootID)
		if err != nil {
			return v, err
		}
	}
	if !v.Enabled || !v.Ready || !v.Active {
		return v, denied
	}
	return v, nil
}

// DialogTaskIntake reuses the same primary workspace lock and cutover as Web/CLI.
// The model supplies a title and optional delivery goal; the workspace binds the project, actor and worker.
// A tool callback cannot undo an explicit revocation.
func (c *PilotControl) DialogTaskIntake(app *AppContext) mindfs.ProjectTaskIntake {
	return c.projectTaskIntake(app, false)
}
func (c *PilotControl) projectTaskIntake(app *AppContext, tree bool) mindfs.ProjectTaskIntake {
	return func(ctx context.Context, main mindfs.ProjectContext, name, body string, recheck func() error) (string, error) {
		denied := errors.New("project task creation unavailable")
		if c == nil || c.Snapshot == nil || c.Workspace == nil || app.ProjectPilotControl != c || recheck == nil {
			return "", denied
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		svc := app.Kanban
		v, err := c.Workspace(ctx, main.RootID)
		if err != nil || v.Main != main || !v.Active || !v.Ready || svc.ApprovalUser() == "" || svc.ApprovalUser() != app.RuntimeUserID() {
			return "", denied
		}
		if err = recheck(); err != nil {
			return "", err
		}
		split, _ := mindfs.ProjectTaskSplitFromContext(ctx)
		in := mindfs.CreateTaskInput{RootID: main.RootID, Name: name, Input: body, CreateWorktree: tree || split.CreateWorktree, Agent: split.Agent, Model: split.Model, Effort: split.Effort}
		detail, replay, complete, err := svc.CreateBoundProjectTaskOnce(ctx, in, main)
		if err != nil {
			if detail.Task.ID != "" {
				_ = svc.SyncBoundProjectTaskIndex(ctx, main, detail.Task.ID)
			}
			return detail.Task.ID, err
		}
		id := detail.Task.ID
		if replay && complete {
			bound, found, err := svc.ProjectContextForTask(ctx, main.RootID, id)
			if err != nil || !found || bound.Ref != main.Ref || bound.OwnerID != main.OwnerID || bound.ProjectID != main.ProjectID {
				return id, errors.New("project intake binding unavailable")
			}
			pre, err := svc.ProjectTaskRoute(ctx, main.RootID, id)
			if err != nil || pre.Owner != mindfs.ProjectCutoverSideProject || !pre.Eligible {
				return id, errors.New("project intake authorization unavailable")
			}
			return id, nil
		}
		if split.Launch == "ordinary" {
			if err = svc.SyncBoundProjectTaskIndex(ctx, main, id); err == nil {
				err = recheck()
			}
			if err == nil {
				var handled bool
				handled, err = svc.StartOrdinaryTask(ctx, main.RootID, id)
				if err == nil && !handled {
					err = errors.New("ordinary intake unavailable")
				}
			}
		} else {
			err = c.takeNewTask(ctx, svc, v, id, in)
		}
		if err != nil {
			return id, err
		}
		if err = svc.CompleteProjectTaskIntake(ctx, main.RootID, id); err != nil {
			return id, err
		}
		return id, nil
	}
}
