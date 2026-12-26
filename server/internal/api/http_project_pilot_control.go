package api

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"mindfs/server/internal/kanban"
)

// PilotControl is installed only for the target node's primary workspace.
// The token identifies a snapshot. It never grants permission by itself.
type PilotControl struct {
	mu        sync.Mutex
	Workspace func(context.Context, string) (ProjectWorkspace, error)
	Snapshot  func(context.Context, kanban.ProjectPilotPreflight) (PilotSnapshot, error)
}
type PilotSnapshot struct {
	Token                                    string
	Generation                               int64
	Active, AdapterReady, Revocable, Revoked bool
	Propose                                  func(context.Context, string) error
	Initialize                               func(context.Context) error
	ChangeRead                               func(context.Context, bool) error
}

type pilotCommand struct {
	Action         string `json:"action"`
	Instruction    string `json:"instruction,omitempty"`
	Generation     *int64 `json:"generation"`
	ReadGeneration *int64 `json:"read_mandate_generation"`
	Token          string `json:"binding_token"`
}

func (h *HTTPHandler) handleTaskProjectPilot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	c := h.AppContext.ProjectPilotControl
	if c == nil || c.Snapshot == nil || lifecycleForwarded(r) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		respondError(w, 403, errInvalidRequest("primary project account required"))
		return
	}
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	root, task := q.Get("root_id"), chi.URLParam(r, "id")
	ct, _, ctErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(q["root_id"]) != 1 || len(q["user"]) > 1 || q.Has("root") || q.Has("node") || q.Has("node_id") || root == "" || task == "" || strings.TrimSpace(root) != root || ctErr != nil || ct != "application/json" {
		respondError(w, 400, errInvalidRequest("invalid pilot target"))
		return
	}
	var cmd pilotCommand
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if dec.Decode(&cmd) != nil || dec.Decode(&struct{}{}) != io.EOF || cmd.Generation == nil || cmd.ReadGeneration == nil || cmd.Token == "" || (cmd.Action != "propose" && cmd.Instruction != "") {
		respondError(w, 400, errInvalidRequest("invalid pilot command"))
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if svc.Roots == nil || !h.projectPilotRootExists(svc, root) {
		respondError(w, 404, errInvalidRequest("task not found"))
		return
	}
	ctx := r.Context()
	conflict := func() { respondError(w, 409, errInvalidRequest("pilot changed or unavailable; refresh preflight")) }
	pre, err := svc.ProjectPilotPreflight(ctx, root, task)
	if err != nil || (!pre.MainSameGeneration && cmd.Action != "initialize") || pre.Generation != *cmd.Generation {
		conflict()
		return
	}
	v, err := c.Snapshot(ctx, pre)
	if err != nil || v.Token != cmd.Token || v.Generation != *cmd.ReadGeneration {
		conflict()
		return
	}
	switch cmd.Action {
	case "initialize":
		if pre.BindingState != kanban.ProjectPilotBindingNone || v.Initialize == nil {
			conflict()
			return
		}
		err = v.Initialize(ctx)
	case "propose":
		instruction := strings.TrimSpace(cmd.Instruction)
		if instruction == "" || !v.AdapterReady || !v.Active || !pre.Pilot.Eligible || !pre.ExplicitPilot || v.Propose == nil {
			conflict()
			return
		}
		err = v.Propose(ctx, instruction)
	case "issue_read", "revoke_read":
		issue := cmd.Action == "issue_read"
		if v.ChangeRead == nil || (issue && (v.Active || !v.AdapterReady)) || (!issue && !v.Revocable) {
			conflict()
			return
		}
		err = v.ChangeRead(ctx, issue)
	case "freeze":
		if pre.Frozen || (pre.Owner == kanban.ProjectCutoverSideLegacy && (!v.Active || !v.AdapterReady)) {
			conflict()
			return
		}
		_, err = svc.ProjectPilotFreezeTask(ctx, root, task, pre.Generation)
	case "switch":
		if !v.AdapterReady || !v.Active || pre.Owner != kanban.ProjectCutoverSideLegacy {
			conflict()
			return
		}
		_, err = svc.ProjectPilotSwitchToProjectTask(ctx, root, task, pre.Generation)
	case "register":
		if !v.AdapterReady || !v.Active || svc.ApprovalUser() == "" {
			conflict()
			return
		}
		_, err = svc.ProjectPilotRegister(ctx, root, task, pre.Generation, svc.ApprovalUser(), time.Hour)
	case "revoke":
		_, err = svc.ProjectPilotRevoke(ctx, root, task, pre.Generation)
	case "rollback":
		_, err = svc.ProjectPilotRollbackToLegacyTask(ctx, root, task, pre.Generation)
	default:
		respondError(w, 400, errInvalidRequest("unknown pilot action"))
		return
	}
	if err != nil {
		conflict()
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
