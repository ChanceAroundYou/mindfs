package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/mindfs"
)

func (h *HTTPHandler) forwardRemoteProjectReviewReply(w http.ResponseWriter, r *http.Request, id agentgw.CallerIdentity, row mindfs.ProjectSessionReview, reply string) {
	deny := func() {
		respondError(w, http.StatusForbidden, errors.New("project review reply requires the current worker and delivery"))
	}
	route := row.RemoteRoute
	if h.NodeRole.IsController() || route == nil || id.Role != agentgw.RoleWorker || !id.WorkerBound || id.WorkerExecutionGen != row.ExecutionGen || id.WorkerBindingVersion != row.BindingVersion || id.UserID != row.AccountID || id.RootID != row.RootID || id.SessionKey != row.SessionKey || id.TaskID != row.TaskID || id.RunflowID != row.WorkerRunID || id.RunflowNodeID != row.WorkerNodeID || route.TargetRef.NodeID != h.sessionLinkNode() || h.AgentRouter == nil {
		deny()
		return
	}
	check := func(ctx context.Context) error {
		snap, _, err := h.remoteReviewWorker(ctx, route.TargetRef, id.UserID, id.SessionKey)
		if err != nil || snap.TaskID != row.TaskID || snap.RunID != row.WorkerRunID || snap.WorkerNodeID != row.WorkerNodeID || snap.ExecutionGen != row.ExecutionGen || snap.BindingVersion != row.BindingVersion {
			return errors.New("worker binding changed")
		}
		return nil
	}
	if check(r.Context()) != nil {
		deny()
		return
	}
	cmd := projectPeerCommand{Target: route.OriginRef.NodeID, Account: id.UserID, Root: route.OriginRef.RootID, Action: agentgw.ActionProjectRouterStatus, Ref: route.TargetRef, Review: &projectPeerReview{Operation: "reply", Session: id.SessionKey, RequestID: row.RequestID, Reply: reply}}
	receipt, err := projectPeerIssue(h, cmd, actionclass.Request{}, check)
	if err != nil {
		deny()
		return
	}
	defer func() { projectReceipts.Lock(); delete(projectReceipts.entries, receipt); projectReceipts.Unlock() }()
	cmd.Receipt = receipt
	body, err := json.Marshal(cmd)
	if err != nil {
		deny()
		return
	}
	result, err := h.AgentRouter.PostProjectViaController(r.Context(), id.UserID, body, map[string]string{dispatchNodeTokenHeader: h.DispatchNodeToken})
	if err != nil || result.StatusCode != http.StatusOK {
		respondError(w, http.StatusConflict, errors.New("reply outcome requires verification by request number"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write(result.Body)
}

// The callback consumes the receipt and verifies B's persisted delivery. A
// concurrent steer may be settling; wait only briefly and never inject again.
func (h *HTTPHandler) verifyRemoteProjectReviewSource(w http.ResponseWriter, r *http.Request, cmd projectPeerCommand) {
	entry, ok := h.consumeProjectPeerReceipt(cmd)
	if !ok || entry.authority.Actor.Role != "" || entry.turnCheck == nil || entry.turnCheck(r.Context()) != nil {
		http.Error(w, "inactive review worker", http.StatusForbidden)
		return
	}
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		row, err := h.AppContext.Kanban.GetProjectSessionReview(r.Context(), cmd.Ref.RootID, cmd.Review.RequestID)
		if err != nil || row.RemoteRoute == nil || row.RemoteRoute.TargetRef != cmd.Ref || row.RemoteRoute.OriginRef.NodeID != cmd.Target || row.RemoteRoute.OriginRef.RootID != cmd.Root || row.AccountID != cmd.Account || row.SessionKey != cmd.Review.Session || entry.turnCheck(r.Context()) != nil {
			http.Error(w, "review delivery unavailable", http.StatusForbidden)
			return
		}
		if row.DeliveryState == "submitted" || row.DeliveryState == "delivered" {
			respondJSON(w, http.StatusOK, mindfs.ProjectSessionReviewDeliveryProofFromRow(row))
			return
		}
		if row.DeliveryState != "dispatching" {
			http.Error(w, "review delivery unknown", http.StatusConflict)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-deadline.C:
			http.Error(w, "review delivery unknown", http.StatusConflict)
			return
		case <-ticker.C:
		}
	}
}

func (h *HTTPHandler) receiveRemoteProjectReviewReply(w http.ResponseWriter, r *http.Request, cmd projectPeerCommand) {
	deny := func() { http.Error(w, "project review reply unavailable", http.StatusForbidden) }
	if !h.NodeRole.IsController() || h.AppContext == nil || h.AppContext.Kanban == nil || h.AgentRouter == nil || h.ProjectRefs == nil || cmd.Target != h.sessionLinkNode() {
		deny()
		return
	}
	peer, ok := h.AgentRouter.SessionPeer(r.Context(), cmd.Ref.NodeID)
	if !ok || peer.ID != cmd.Ref.NodeID || peer.Role != "worker" && peer.Role != "edge" {
		deny()
		return
	}
	current, err := h.ProjectRefs.ResolveProjectRef(cmd.Ref.NodeID, cmd.Ref.RootID)
	if err != nil || current != cmd.Ref {
		deny()
		return
	}
	row, err := h.AppContext.Kanban.GetProjectSessionReview(r.Context(), cmd.Root, cmd.Review.RequestID)
	if err != nil || row.RemoteRoute == nil || row.RemoteRoute.TargetRef != cmd.Ref || row.RemoteRoute.OriginRef.NodeID != cmd.Target || row.RemoteRoute.OriginRef.RootID != cmd.Root || row.AccountID != cmd.Account || row.SessionKey != cmd.Review.Session {
		deny()
		return
	}
	current, err = h.ProjectRefs.ResolveProjectRef(cmd.Target, cmd.Root)
	if err != nil || current != row.RemoteRoute.OriginRef {
		deny()
		return
	}
	data, err := json.Marshal(cmd)
	if err != nil {
		deny()
		return
	}
	result, err := h.AgentRouter.PostProjectSourceCheck(r.Context(), peer, cmd.Account, data, map[string]string{dispatchNodeTokenHeader: h.DispatchNodeToken, lifecycleOriginNodeHeaderName: h.sessionLinkNode()})
	var proof mindfs.ProjectSessionReviewDeliveryProof
	if err != nil || result.StatusCode != http.StatusOK || json.Unmarshal(result.Body, &proof) != nil || !mindfs.ReviewDeliveryMatches(row, proof) {
		deny()
		return
	}
	current, err = h.ProjectRefs.ResolveProjectRef(cmd.Target, cmd.Root)
	if err != nil || current != row.RemoteRoute.OriginRef || !h.activePeerAccount(cmd.Account) {
		deny()
		return
	}
	current, err = h.ProjectRefs.ResolveProjectRef(cmd.Ref.NodeID, cmd.Ref.RootID)
	if err != nil || current != cmd.Ref {
		deny()
		return
	}
	if h.ProjectSessionReviewRecheck == nil || h.ProjectSessionReviewRecheck(r.Context(), reviewOriginRequest(cmd.Account, row.RemoteRoute, row.RequestID, row.SessionKey)) != nil {
		deny()
		return
	}
	recorded, created, err := h.AppContext.Kanban.RecordRemoteProjectSessionReviewReply(r.Context(), cmd.Root, mindfs.ProjectSessionReviewReply{RequestID: cmd.Review.RequestID, AccountID: cmd.Account, NodeID: cmd.Ref.NodeID, SessionKey: cmd.Review.Session, TaskID: proof.TaskID, Body: cmd.Review.Reply}, proof)
	if err != nil {
		respondError(w, http.StatusConflict, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"request_id": recorded.RequestID, "state": reviewStateLabel(recorded), "reply_received": recorded.RepliedAt != "", "wake_dispatched": created, "execution": "unknown"})
}
