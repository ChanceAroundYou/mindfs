package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"mindfs/server/internal/mindfs"
)

// The authenticated task endpoint owns dispatch. Preparing the project only
// supplies a trusted local identity. It does not issue a grant or run a model.
func (h *HTTPHandler) ordinaryTaskOwner(ctx context.Context, root string) (*mindfs.ProjectContext, bool) {
	c := h.AppContext.ProjectPilotControl
	if c == nil || c.Workspace == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	v, err := c.Workspace(ctx, root)
	if err == nil && !v.Enabled && v.Access.Initialize != nil {
		if err = v.Access.Initialize(ctx); err == nil {
			v, err = c.Workspace(ctx, root)
		}
	}
	if err != nil || !v.Enabled || v.RootID != root || v.Main.RootID != root || v.Main.ContextKey != mindfs.ProjectMainContextKey {
		return nil, true
	}
	return &v.Main, !v.Active
}

func (h *HTTPHandler) createOrdinaryTask(w http.ResponseWriter, r *http.Request, svc *mindfs.Service, in mindfs.CreateTaskInput) {
	if !h.projectOriginAllowed(r) {
		respondError(w, http.StatusForbidden, errInvalidRequest("task origin not allowed"))
		return
	}
	in.WorkflowChoice = strings.TrimSpace(in.WorkflowChoice)
	in.WorkflowVersionID = strings.TrimSpace(in.WorkflowVersionID)
	if in.WorkflowChoice == mindfs.CommentWorkflowChoiceSpecified {
		if in.WorkflowVersionID == "" || strings.TrimSpace(in.Input) == "" {
			respondError(w, 400, errInvalidRequest("specified workflow requires input and workflow_version_id"))
			return
		}
		version, err := svc.ResolveProjectSelectedWorkflow(r.Context(), in.RootID, in.WorkflowVersionID)
		if err != nil {
			respondError(w, 400, err)
			return
		}
		in.WorkflowVersionID, in.ProjectWorkflowSnapshot = version.Version, &version
		if !mindfs.IsRoutineProjectGraph(version.Graph) {
			// Keep non-routine graphs on the reviewed path. Never silently
			// substitute a direct worker when that path is unavailable.
			if !h.createWorkspaceTask(w, r, in, true) {
				respondError(w, 409, errInvalidRequest("workflow requires project approval; no task created"))
			}
			return
		}
	} else if in.WorkflowVersionID != "" {
		respondError(w, 400, errInvalidRequest("workflow_version_id requires workflow_choice=specified"))
		return
	}
	main, pending := h.ordinaryTaskOwner(r.Context(), in.RootID)
	detail, err := svc.CreateOrdinaryTask(r.Context(), in, main)
	if detail.Task.ID == "" {
		if err == nil {
			err = errors.New("task creation returned no task")
		}
		respondError(w, http.StatusBadRequest, h.enrichRootNotFoundError(err, in.RootID, r.URL.Query().Get(userQueryParam)))
		return
	}
	// Once the card exists clients must be able to recover it, including
	// when dispatch failed. Keep the original subscription in this response.
	detail.ProjectHandoffPending = detail.ProjectHandoffPending || pending
	if err != nil {
		detail.DispatchError = err.Error()
	}
	h.broadcastTaskUpdated(in.RootID, detail)
	respondJSON(w, http.StatusOK, h.withTaskWake(r, detail))
}
