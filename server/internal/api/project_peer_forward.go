package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/mindfs"
)

// A worker binds the exact operation to its live owner turn. Only the
// controller can route the callback to the individually authenticated source.
// Ref identifies the source here. The controller resolves the destination
// independently and issues a separate receipt for the destination.
func (h *HTTPHandler) forwardOwnerProject(ctx context.Context, cmd projectPeerCommand, check func(context.Context) error) ([]byte, error) {
	if check == nil || h.NodeRole.IsController() || cmd.Ref.NodeID != h.sessionLinkNode() || cmd.Target == cmd.Ref.NodeID || h.AgentRouter == nil || !h.activePeerAccount(cmd.Account) {
		return nil, errors.New("project source unavailable")
	}
	if err := check(ctx); err != nil {
		return nil, err
	}
	receipt, err := projectPeerIssue(h, cmd, actionclass.Request{}, check)
	if err != nil {
		return nil, err
	}
	defer func() { projectReceipts.Lock(); delete(projectReceipts.entries, receipt); projectReceipts.Unlock() }()
	cmd.Receipt = receipt
	data, err := json.Marshal(cmd)
	if err != nil {
		return nil, err
	}
	resp, err := h.AgentRouter.PostProjectViaController(ctx, cmd.Account, data, map[string]string{dispatchNodeTokenHeader: h.DispatchNodeToken})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("project controller could not verify or dispatch peer request")
	}
	return resp.Body, nil
}

func (h *HTTPHandler) activePeerAccount(id string) bool {
	if id == "" || h.AppContext == nil || h.AppContext.Auth == nil || h.AppContext.RuntimeUserID() != id {
		return false
	}
	u, err := h.AppContext.Auth.Get(id)
	return err == nil && !u.Disabled
}

func (h *HTTPHandler) readProjectForward(w http.ResponseWriter, r *http.Request, cmd *projectPeerCommand) bool {
	w.Header().Set("Cache-Control", "no-store")
	if !h.lifecycleNodeTokenOK(r) || h.AppContext == nil || !h.projectOriginAllowed(r) {
		http.Error(w, "project source unavailable", 403)
		return false
	}
	if !decodeProjectCommand(w, r, cmd) {
		return false
	}
	if cmd.Read != nil || !cmd.validAction() || !h.activePeerAccount(cmd.Account) || len(r.URL.Query()["user"]) != 1 || r.URL.Query().Get("user") != cmd.Account || cmd.Receipt == "" || cmd.Target == "" || cmd.Root == "" || strings.TrimSpace(cmd.Root) != cmd.Root || cmd.Ref.NodeID == "" || cmd.Ref.NodeID == cmd.Target || (cmd.Review == nil && (!peerCommandAllowed(cmd.Action) || cmd.Write.Action() != string(cmd.Action))) || (cmd.Review != nil && cmd.Review.Operation != "reply") {
		http.Error(w, "project operation unavailable", 403)
		return false
	}
	return true
}

func (h *HTTPHandler) handleProjectSourceCheck(w http.ResponseWriter, r *http.Request) {
	var cmd projectPeerCommand
	if !h.readProjectForward(w, r, &cmd) {
		return
	}
	if h.NodeRole.IsController() || cmd.Ref.NodeID != h.sessionLinkNode() {
		http.Error(w, "invalid project source", 403)
		return
	}
	if cmd.Review != nil {
		h.verifyRemoteProjectReviewSource(w, r, cmd)
		return
	}
	entry, ok := h.consumeProjectPeerReceipt(cmd)
	if !ok || entry.authority.Actor.Role != "" || entry.turnCheck == nil || entry.turnCheck(r.Context()) != nil {
		http.Error(w, "inactive project turn", 403)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *HTTPHandler) handleProjectViaController(w http.ResponseWriter, r *http.Request) {
	var src projectPeerCommand
	if !h.readProjectForward(w, r, &src) {
		return
	}
	if src.Review != nil {
		h.receiveRemoteProjectReviewReply(w, r, src)
		return
	}
	deny := func() { http.Error(w, "project forward unavailable", http.StatusForbidden) }
	if !h.NodeRole.IsController() || h.NodeID == "" || h.AgentRouter == nil || h.ProjectRefs == nil || src.Ref.NodeID == h.NodeID || h.ProjectRouterPeerRecheck == nil {
		deny()
		return
	}
	ctx := r.Context()
	source, ok := h.AgentRouter.SessionPeer(ctx, src.Ref.NodeID)
	if !ok || source.ID != src.Ref.NodeID || (source.Role != "worker" && source.Role != "edge") {
		deny()
		return
	}
	target, err := h.ProjectRefs.ResolveProjectRef(src.Target, src.Root)
	if err != nil || target.NodeID != src.Target || target.RootID != src.Root || target.ProjectID == "" || target.RootInstance == "" || target.Revision <= 0 {
		deny()
		return
	}
	req := actionclass.Request{Actor: actionclass.ManagedActor{UserID: src.Account, Role: actionclass.RoleRouter, NodeID: source.ID, RootID: src.Ref.RootID, SessionKey: mindfs.RouterSessionKeyForProjectContext(src.Ref.ProjectID, mindfs.ProjectMainContextKey), Source: actionclass.SourceManagedToken, Resolved: true}, Action: actionclass.Action(src.Action), Target: actionclass.Target{ProjectRef: target, NodeID: target.NodeID, RootID: target.RootID, State: actionclass.TargetActive}}
	check := func(ctx context.Context) error {
		current, err := h.ProjectRefs.ResolveProjectRef(src.Ref.NodeID, src.Ref.RootID)
		if err != nil || current != src.Ref || !h.activePeerAccount(src.Account) {
			return errors.New("project source changed")
		}
		return h.ProjectRouterPeerRecheck(ctx, req)
	}
	if check(ctx) != nil {
		deny()
		return
	}
	headers := map[string]string{dispatchNodeTokenHeader: h.DispatchNodeToken, lifecycleOriginNodeHeaderName: h.NodeID}
	confirm := func(ctx context.Context) error {
		if err := check(ctx); err != nil {
			return err
		}
		data, err := json.Marshal(src)
		if err != nil {
			return err
		}
		resp, err := h.AgentRouter.PostProjectSourceCheck(ctx, source, src.Account, data, headers)
		if err != nil || resp.StatusCode != http.StatusNoContent {
			return errors.New("project source did not confirm")
		}
		return nil
	}
	cmd := src
	cmd.Ref, cmd.Receipt = target, ""
	if src.Target == h.NodeID {
		c := h.AppContext.ProjectPilotControl
		if c == nil || c.Workspace == nil || h.ProjectPeerStatusRecheck == nil || (cmd.Action != agentgw.ActionProjectRouterEditDocument && confirm(ctx) != nil) || h.ProjectPeerStatusRecheck(ctx, target) != nil {
			deny()
			return
		}
		if cmd.Write != nil {
			h.executeProjectPeerWrite(w, r, c, cmd, nil, confirm)
		} else if cmd.DocumentRequestID != "" {
			h.servePeerDocumentReceipt(w, r, cmd)
		} else if cmd.DocumentPath != "" {
			h.servePeerDocument(w, r, cmd)
		} else {
			h.projectStatus(w, r, c, cmd.Root)
		}
		return
	}
	dest, ok := h.AgentRouter.SessionPeer(ctx, src.Target)
	if !ok || dest.ID != src.Target {
		deny()
		return
	}
	cmd.Receipt, err = projectPeerIssue(h, cmd, req, confirm)
	if err != nil {
		deny()
		return
	}
	data, err := json.Marshal(cmd)
	if err != nil {
		deny()
		return
	}
	resp, err := h.AgentRouter.PostControllerProjectPeer(ctx, dest, cmd.Account, data, headers)
	h.writeAgentResponse(w, resp, err)
}
