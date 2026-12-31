package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/mindfs"
)

// projectPeerCommand carries one receipt-bound request bound to a verified project.
type projectPeerCommand struct {
	Review            *projectPeerReview       `json:"review,omitempty"`
	Message           *projectPeerMessage      `json:"message,omitempty"`
	Read              *projectPeerRead         `json:"read,omitempty"`
	DocumentPath      string                   `json:"document_path,omitempty"`
	DocumentRequestID string                   `json:"document_request_id,omitempty"`
	Target            string                   `json:"target"`
	Account           string                   `json:"account"`
	Root              string                   `json:"root"`
	Action            agentgw.ActionKind       `json:"action"`
	Receipt           string                   `json:"receipt,omitempty"`
	Write             *mindfs.ProjectPeerWrite `json:"write,omitempty"`
	Ref               controlsync.ProjectRef   `json:"project_ref"`
}

func (h *HTTPHandler) forwardProjectCommand(w http.ResponseWriter, r *http.Request, id agentgw.CallerIdentity, action agentgw.ActionKind, q url.Values) {
	target := q.Get("node")
	from := h.sessionLinkNode()
	root := q.Get("root")
	if target == "" || len(q["node"]) != 1 || strings.TrimSpace(target) != target || q.Has("task") {
		respondError(w, 400, errInvalidRequest("invalid project command target"))
		return
	}
	if !peerCommandAllowed(action) || action == agentgw.ActionProjectRouterEditDocument {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("remote project write unavailable"))
		return
	}
	if id.Role == agentgw.RoleOperator && !isAuthenticatedOperator(r, id) {
		respondError(w, http.StatusForbidden, errInvalidRequest("authenticated operator required"))
		return
	}
	// Resolve the origin from the local gateway even if the caller was
	// registered before the node acquired a permanent identifier.
	id.NodeName = from
	if h.LocalAgentAuthority == nil || h.TargetExecutionRecheck == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("project authority unavailable"))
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
	var write *mindfs.ProjectPeerWrite
	if action != agentgw.ActionProjectRouterStatus {
		write = &mindfs.ProjectPeerWrite{}
		if !decodeProjectCommand(w, r, write) {
			return
		}
		if action == agentgw.ActionProjectRouterCreate && write.RequestID == "" {
			write.RequestID = r.Header.Get("X-MindFS-Request-ID")
		}
		if write.Action() != string(action) || write.Goal != "" || write.Sequence != 0 {
			respondError(w, 400, errInvalidRequest("invalid remote project command"))
			return
		}
		if action == agentgw.ActionProjectRouterCreate {
			write.RequestID = peerIntakeKey(from, id.UserID, string(id.Role), id.SessionKey, ref.ProjectID, write.RequestID)
		}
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
	cmd := projectPeerCommand{Target: peer.ID, Account: id.UserID, Root: root, Action: action, Ref: ref, Write: write}
	// Only the configured primary can currently attest an originating caller.
	if !h.NodeRole.IsController() {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("verified project operation unavailable"))
		return
	}
	authorityRequest, _ := h.localAgentActionRequest(r, in)
	if authorityRequest.Target.ProjectRef != ref {
		respondError(w, http.StatusForbidden, errInvalidRequest("project binding changed"))
		return
	}
	h.postProjectCommand(w, r, cmd, authorityRequest, peer, from)
}

func (h *HTTPHandler) postProjectCommand(w http.ResponseWriter, r *http.Request, cmd projectPeerCommand, authorityRequest actionclass.Request, peer agentgw.Node, from string) {
	receipt, err := projectPeerIssue(h, cmd, authorityRequest, nil)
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
	resp, err := h.AgentRouter.PostControllerProjectPeer(r.Context(), peer, cmd.Account, data, map[string]string{dispatchNodeTokenHeader: h.DispatchNodeToken, lifecycleOriginNodeHeaderName: from})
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
	if !cmd.validAction() || cmd.Receipt == "" || cmd.Target != local || cmd.Root == "" || strings.TrimSpace(cmd.Root) != cmd.Root || h.AppContext == nil || cmd.Account == "" || cmd.Account != h.AppContext.RuntimeUserID() || len(r.URL.Query()["user"]) != 1 || r.URL.Query().Get("user") != cmd.Account {
		respondError(w, http.StatusForbidden, errInvalidRequest("verified project peer required"))
		return
	}
	body, err := json.Marshal(cmd)
	if err != nil {
		respondError(w, http.StatusForbidden, errInvalidRequest("invalid receipt"))
		return
	}
	confirm := func(ctx context.Context) error {
		result, err := h.AgentRouter.CheckProjectReceipt(ctx, cmd.Account, body, map[string]string{dispatchNodeTokenHeader: h.DispatchNodeToken})
		if err != nil || result.StatusCode != http.StatusNoContent {
			return errors.New("invalid project receipt")
		}
		return nil
	}
	if cmd.Action != agentgw.ActionProjectRouterEditDocument && confirm(r.Context()) != nil {
		respondError(w, http.StatusForbidden, errInvalidRequest("invalid project receipt"))
		return
	}
	if cmd.Review != nil {
		h.serveProjectReviewPeer(w, r, cmd)
		return
	}
	if cmd.Message != nil {
		h.serveChatProjectMessage(w, r, cmd)
		return
	}
	if cmd.DocumentPath != "" {
		if cmd.DocumentRequestID != "" {
			h.servePeerDocumentReceipt(w, r, cmd)
			return
		}
		h.servePeerDocument(w, r, cmd)
		return
	}
	if cmd.Read != nil {
		h.serveChatRead(w, r, cmd)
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
	if cmd.Write != nil {
		h.executeProjectPeerWrite(w, r, c, cmd, nil, confirm)
		return
	}
	h.projectStatus(w, r, c, cmd.Root)
}

// ReadProjectPeerForTurn is wired only by the controller to its own Kanban
// service. The live turn, source profile and both project bindings are
// server-owned; the tool supplies only the destination node and root.
func (h *HTTPHandler) ReadProjectPeerForTurn(ctx context.Context, turn *mindfs.ProjectContextTurn, node, root string, sourceReadCheck func(context.Context) error) ([]byte, error) {
	return h.runProjectPeerForTurn(ctx, turn, node, root, nil, sourceReadCheck)
}

func (h *HTTPHandler) WriteProjectPeerForTurn(ctx context.Context, turn *mindfs.ProjectContextTurn, node, root string, write mindfs.ProjectPeerWrite, check func(context.Context) error) ([]byte, error) {
	if turn == nil || (!turn.LiveProjectOwner(ctx) && (write.Document != nil || !turn.CanCreateProjectTask())) || write.Action() == "" {
		return nil, errors.New("project peer write unavailable for this identity")
	}
	if write.RequestID != "" {
		write.RequestID = peerIntakeKey(turn.Ref.NodeID, turn.Ref.ProjectID, turn.Ref.RootInstance, turn.SessionKey, write.RequestID)
	}
	return h.runProjectPeerForTurn(ctx, turn, node, root, &write, check)
}
func (h *HTTPHandler) runProjectPeerForTurn(ctx context.Context, turn *mindfs.ProjectContextTurn, node, root string, write *mindfs.ProjectPeerWrite, sourceReadCheck func(context.Context) error) ([]byte, error) {
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil || sourceReadCheck == nil || h.ProjectRefs == nil || h.ProjectPeerStatusRecheck == nil {
		return nil, errors.New("project peer authority unavailable")
	}
	svc := h.AppContext.Kanban
	if err := svc.ValidateProjectPeerSource(ctx, turn); err != nil {
		return nil, err
	}
	from, account := h.sessionLinkNode(), h.AppContext.RuntimeUserID()
	if h.AppContext.Auth == nil {
		return nil, errors.New("account identity unavailable")
	}
	user, err := h.AppContext.Auth.Get(account)
	if err != nil || user.Disabled {
		return nil, errors.New("account no longer active")
	}
	if from == "" || account == "" || turn.Ref.NodeID != from || turn.Ref.RootID != turn.RootID {
		return nil, errors.New("project source mismatch")
	}
	source, err := h.ProjectRefs.ResolveProjectRef(from, turn.RootID)
	if err != nil || source != turn.Ref {
		return nil, errors.New("source project binding changed")
	}
	path := mindfs.ProjectPeerReadPathFromContext(ctx)
	documentRequestID := mindfs.ProjectPeerDocumentRequestFromContext(ctx)
	if documentRequestID != "" {
		if path == "" || write != nil {
			return nil, errors.New("project document receipt request unavailable")
		}
		documentRequestID = peerIntakeKey(turn.Ref.NodeID, turn.Ref.ProjectID, turn.Ref.RootInstance, turn.SessionKey, documentRequestID)
	}
	if path != "" && write != nil {
		return nil, errors.New("project file read unavailable")
	}
	if node == from {
		if !turn.LiveProjectOwner(ctx) {
			return nil, errors.New("project owner required")
		}
		if root == "" || root == turn.RootID {
			return nil, errors.New("distinct target project required")
		}
		ref, err := h.ProjectRefs.ResolveProjectRef(from, root)
		if err != nil || ref.NodeID != from || ref.RootID != root || ref.ProjectID == "" || ref.RootInstance == "" || ref.Revision <= 0 || ref.ProjectID == turn.ProjectID {
			return nil, errors.New("target project unavailable")
		}
		check := func(call context.Context) error {
			if !turn.LiveProjectOwner(call) {
				return errors.New("project owner revoked")
			}
			if err := svc.RecheckProjectPeerSource(call, turn); err != nil {
				return err
			}
			if !h.activePeerAccount(account) {
				return errors.New("account no longer active")
			}
			current, err := h.ProjectRefs.ResolveProjectRef(from, turn.RootID)
			if err != nil || current != turn.Ref {
				return errors.New("source project binding changed")
			}
			if err := sourceReadCheck(call); err != nil {
				return err
			}
			return h.ProjectPeerStatusRecheck(call, turn.Ref)
		}
		if documentRequestID != "" {
			both := func(call context.Context) error {
				if err := check(call); err != nil {
					return err
				}
				_, err := h.observeLocalProjectPeer(call, h.AppContext.ProjectPilotControl, root, ref)
				return err
			}
			receipt, err := svc.ReadPeerDocumentReceipt(ctx, ref, documentRequestID, path, both)
			return []byte(receipt), err
		}
		if path != "" {
			both := func(call context.Context) error {
				if err := check(call); err != nil {
					return err
				}
				_, err := h.observeLocalProjectPeer(call, h.AppContext.ProjectPilotControl, root, ref)
				return err
			}
			return svc.ReadLocalPeerDocument(ctx, ref, path, both)
		}
		return h.executeLocalProjectPeer(ctx, h.AppContext.ProjectPilotControl, projectPeerCommand{Target: from, Account: account, Root: root, Action: agentgw.ActionKind(write.Action()), Ref: ref, Write: write}, check)
	}
	if h.LocalAgentAuthority == nil || h.NodeRole.IsController() && h.ProjectRouterPeerRecheck == nil || h.AgentRouter == nil || !h.DispatchRemoteEnabled || h.DispatchNodeToken == "" {
		return nil, errors.New("project peer connection unavailable")
	}
	peer, ok := h.AgentRouter.SessionPeer(ctx, node)
	if !ok || peer.ID == from {
		return nil, errors.New("unknown project peer")
	}
	if !h.NodeRole.IsController() {
		return h.forwardOwnerProject(ctx, projectPeerCommand{Target: peer.ID, Ref: turn.Ref, Root: root, Account: account, Action: agentgw.ActionKind(write.Action()), Write: write, DocumentPath: path, DocumentRequestID: documentRequestID}, func(call context.Context) error {
			if !turn.LiveProjectOwner(call) || svc.RecheckProjectPeerSource(call, turn) != nil || h.ProjectPeerStatusRecheck == nil || h.ProjectPeerStatusRecheck(call, turn.Ref) != nil {
				return errors.New("project source changed")
			}
			return sourceReadCheck(call)
		})
	}
	ref, err := h.ProjectRefs.ResolveProjectRef(peer.ID, root)
	if err != nil || ref.ProjectID == "" || ref.RootInstance == "" || ref.Revision <= 0 {
		return nil, errors.New("target project unavailable")
	}
	req := actionclass.Request{Actor: actionclass.ManagedActor{UserID: account, Role: actionclass.RoleRouter, NodeID: from, RootID: turn.RootID, SessionKey: turn.SessionKey, Source: actionclass.SourceManagedToken, Resolved: true}, Action: actionclass.Action(agentgw.ActionKind(write.Action())), Target: actionclass.Target{ProjectRef: ref, NodeID: peer.ID, RootID: root, SessionKey: turn.SessionKey, State: actionclass.TargetActive}}
	authorize := func(check context.Context) error {
		if err := svc.RecheckProjectPeerSource(check, turn); err != nil {
			return err
		}
		current, err := h.ProjectRefs.ResolveProjectRef(from, turn.RootID)
		if err != nil || current != turn.Ref {
			return errors.New("source project binding changed")
		}
		if err := sourceReadCheck(check); err != nil {
			return err
		}
		return h.ProjectRouterPeerRecheck(check, req)
	}
	if err := authorize(ctx); err != nil {
		return nil, err
	}
	cmd := projectPeerCommand{Target: peer.ID, Account: account, Root: root, Action: agentgw.ActionKind(write.Action()), Ref: ref, Write: write, DocumentPath: path, DocumentRequestID: documentRequestID}
	receipt, err := projectPeerIssue(h, cmd, req, authorize)
	if err != nil {
		return nil, err
	}
	cmd.Receipt = receipt
	data, err := json.Marshal(cmd)
	if err != nil {
		return nil, err
	}
	resp, err := h.AgentRouter.PostControllerProjectPeer(ctx, peer, account, data, map[string]string{dispatchNodeTokenHeader: h.DispatchNodeToken, lifecycleOriginNodeHeaderName: from})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("project peer command failed: HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func (h *HTTPHandler) executeLocalProjectPeer(ctx context.Context, c *PilotControl, cmd projectPeerCommand, check func(context.Context) error) ([]byte, error) {
	if c == nil || h.ProjectPeerStatusRecheck == nil || check == nil || check(ctx) != nil || h.ProjectPeerStatusRecheck(ctx, cmd.Ref) != nil {
		return nil, errors.New("project source or target unavailable")
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
	if cmd.Write == nil {
		v, err := h.observeLocalProjectPeer(ctx, c, cmd.Root, cmd.Ref)
		if err != nil {
			return nil, err
		}
		observed := &PilotControl{Observe: func(context.Context, string) (ProjectWorkspace, error) { return v, nil }, Snapshot: c.Snapshot}
		h.projectStatus(w, r, observed, cmd.Root)
		if check(ctx) != nil {
			return nil, errors.New("project source changed")
		}
		if _, err := h.observeLocalProjectPeer(ctx, c, cmd.Root, cmd.Ref); err != nil {
			return nil, err
		}
	} else {
		if c.Workspace == nil {
			return nil, errors.New("target workspace unavailable")
		}
		h.executeProjectPeerWrite(w, r, c, cmd, check, check)
	}
	if w.Code != http.StatusOK {
		return nil, fmt.Errorf("project peer command failed: HTTP %d", w.Code)
	}
	return w.Body.Bytes(), nil
}

// observeLocalProjectPeer never initializes a workspace or adopts legacy tasks.
func (h *HTTPHandler) observeLocalProjectPeer(ctx context.Context, c *PilotControl, root string, ref controlsync.ProjectRef) (ProjectWorkspace, error) {
	if h.ProjectPeerStatusRecheck == nil || h.ProjectPeerStatusRecheck(ctx, ref) != nil || c == nil || c.Observe == nil {
		return ProjectWorkspace{}, errors.New("target project unavailable")
	}
	v, err := c.Observe(ctx, root)
	if err != nil || v.RootID != root || v.Main.Ref != ref || !v.Enabled || !v.Active || !v.Ready {
		return ProjectWorkspace{}, errors.New("target workspace changed")
	}
	return v, nil
}
