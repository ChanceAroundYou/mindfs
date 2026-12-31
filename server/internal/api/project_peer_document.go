package api

import (
	"context"
	"net/http"
)

// servePeerDocumentReceipt returns only an existing target-side receipt. The
// caller must carry a source-turn receipt for this exact request and target.
func (h *HTTPHandler) servePeerDocumentReceipt(w http.ResponseWriter, r *http.Request, cmd projectPeerCommand) {
	if h.AppContext == nil || h.AppContext.Kanban == nil || h.ProjectRefs == nil || h.ProjectPeerStatusRecheck == nil || !h.activePeerAccount(cmd.Account) || cmd.DocumentRequestID == "" || cmd.DocumentPath == "" {
		respondError(w, http.StatusForbidden, errInvalidRequest("project document receipt unavailable"))
		return
	}
	check := func(ctx context.Context) error {
		ref, err := h.ProjectRefs.ResolveProjectRef(h.sessionLinkNode(), cmd.Root)
		if err != nil || ref != cmd.Ref || !h.activePeerAccount(cmd.Account) {
			return errInvalidRequest("project binding changed")
		}
		_, err = h.observeLocalProjectPeer(ctx, h.AppContext.ProjectPilotControl, cmd.Root, ref)
		return err
	}
	receipt, err := h.AppContext.Kanban.ReadPeerDocumentReceipt(r.Context(), cmd.Ref, cmd.DocumentRequestID, cmd.DocumentPath, check)
	if err != nil {
		respondError(w, http.StatusForbidden, errInvalidRequest("project document receipt unavailable"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(receipt))
}

// servePeerDocument is only reached after the originating owner turn has
// been confirmed by the controller. Resolve the target again on its node.
func (h *HTTPHandler) servePeerDocument(w http.ResponseWriter, r *http.Request, cmd projectPeerCommand) {
	if h.AppContext == nil || h.AppContext.Kanban == nil || h.ProjectRefs == nil || h.ProjectPeerStatusRecheck == nil || !h.activePeerAccount(cmd.Account) {
		respondError(w, http.StatusForbidden, errInvalidRequest("project document unavailable"))
		return
	}
	check := func(ctx context.Context) error {
		ref, err := h.ProjectRefs.ResolveProjectRef(h.sessionLinkNode(), cmd.Root)
		if err != nil || ref != cmd.Ref || !h.activePeerAccount(cmd.Account) {
			return errInvalidRequest("project binding changed")
		}
		_, err = h.observeLocalProjectPeer(ctx, h.AppContext.ProjectPilotControl, cmd.Root, ref)
		return err
	}
	data, err := h.AppContext.Kanban.ReadLocalPeerDocument(r.Context(), cmd.Ref, cmd.DocumentPath, check)
	if err != nil {
		respondError(w, http.StatusForbidden, errInvalidRequest("project document unavailable"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}
