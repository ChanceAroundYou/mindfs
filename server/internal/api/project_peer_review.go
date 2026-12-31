package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"mindfs/server/internal/mindfs"
)

// A review command is a distinct operation, never a general Router write.
// The entire command is bound to the controller's single-use receipt.
type projectPeerReview struct {
	Operation string                                  `json:"operation"`
	Session   string                                  `json:"session"`
	RequestID string                                  `json:"request_id,omitempty"`
	Input     string                                  `json:"input,omitempty"`
	Reply     string                                  `json:"reply,omitempty"`
	Route     *mindfs.ProjectSessionReviewRemoteRoute `json:"route,omitempty"`
	Snapshot  *projectReviewWorkerSnapshot            `json:"snapshot,omitempty"`
}

func (v *projectPeerReview) valid() bool {
	if v == nil || v.Session == "" || v.Session != strings.TrimSpace(v.Session) {
		return false
	}
	switch v.Operation {
	case "snapshot":
		return v.RequestID == "" && v.Input == "" && v.Reply == "" && v.Route == nil && v.Snapshot == nil
	case "status":
		return v.RequestID != "" && len(v.RequestID) <= 128 && v.RequestID == strings.TrimSpace(v.RequestID) && v.Input == "" && v.Reply == "" && v.Route == nil && v.Snapshot == nil
	case "deliver":
		return v.Reply == "" && v.RequestID != "" && len(v.RequestID) <= 128 && v.RequestID == strings.TrimSpace(v.RequestID) && strings.TrimSpace(v.Input) != "" && len(v.Input) <= mindfs.ProjectSessionReviewMaxBody && v.Route != nil && v.Snapshot != nil && v.Snapshot.SessionKey == v.Session
	case "reply":
		return v.RequestID != "" && len(v.RequestID) <= 128 && v.RequestID == strings.TrimSpace(v.RequestID) && v.Input == "" && strings.TrimSpace(v.Reply) != "" && len(v.Reply) <= mindfs.ProjectSessionReviewMaxBody && v.Route == nil && v.Snapshot == nil
	}
	return false
}

func (h *HTTPHandler) serveProjectReviewPeer(w http.ResponseWriter, r *http.Request, cmd projectPeerCommand) {
	deny := func() { respondError(w, http.StatusForbidden, errors.New("project review worker unavailable")) }
	if !cmd.validAction() || cmd.Ref.NodeID != h.sessionLinkNode() || cmd.Ref.RootID != cmd.Root || !h.activePeerAccount(cmd.Account) {
		deny()
		return
	}
	snap, node, err := h.remoteReviewWorker(r.Context(), cmd.Ref, cmd.Account, cmd.Review.Session)
	if err != nil {
		deny()
		return
	}
	if cmd.Review.Operation == "reply" {
		deny()
		return
	}
	if cmd.Review.Operation == "status" {
		row, err := h.AppContext.Kanban.GetProjectSessionReview(r.Context(), cmd.Root, cmd.Review.RequestID)
		if err != nil || row.RemoteRoute == nil || row.RemoteRoute.TargetRef != cmd.Ref || row.AccountID != cmd.Account || row.SessionKey != cmd.Review.Session || row.TaskID != snap.TaskID || row.WorkerRunID != snap.RunID || row.WorkerNodeID != snap.WorkerNodeID || row.ExecutionGen != snap.ExecutionGen || row.BindingVersion != snap.BindingVersion {
			deny()
			return
		}
		respondJSON(w, http.StatusOK, mindfs.ProjectSessionReviewDeliveryProofFromRow(row))
		return
	}
	if cmd.Review.Operation == "snapshot" {
		respondJSON(w, http.StatusOK, snap)
		return
	}
	v := cmd.Review
	if *v.Snapshot != snap || v.Route.TargetRef != cmd.Ref || v.Route.OriginRef.ProjectID != cmd.Ref.ProjectID || v.Route.OriginRef.NodeID == cmd.Ref.NodeID {
		deny()
		return
	}
	req := mindfs.ProjectSessionReviewRequest{RequestID: v.RequestID, AccountID: cmd.Account, NodeID: cmd.Ref.NodeID, RootID: cmd.Ref.RootID,
		ProjectID: cmd.Ref.ProjectID, SessionKey: snap.SessionKey, ProjectRootInstance: cmd.Ref.RootInstance, ProjectRevision: cmd.Ref.Revision,
		TaskID: snap.TaskID, WorkerRunID: snap.RunID, WorkerNodeID: snap.WorkerNodeID, ExecutionGen: snap.ExecutionGen, BindingVersion: snap.BindingVersion,
		Input: strings.TrimSpace(v.Input), RemoteRoute: v.Route}
	svc := h.AppContext.Kanban
	row, _, err := svc.RegisterProjectSessionReview(r.Context(), req)
	if err != nil {
		respondError(w, http.StatusConflict, err)
		return
	}
	if row.DeliveryState != "" {
		respondJSON(w, http.StatusOK, mindfs.ProjectSessionReviewDeliveryProofFromRow(row))
		return
	}
	row, claimed, err := svc.ClaimProjectSessionReviewDelivery(r.Context(), cmd.Root, v.RequestID)
	if err != nil {
		respondError(w, http.StatusConflict, err)
		return
	}
	if !claimed {
		respondJSON(w, http.StatusOK, mindfs.ProjectSessionReviewDeliveryProofFromRow(row))
		return
	}
	// Once claimed, any uncertain result remains durable and is never re-sent.
	current, _, checkErr := h.remoteReviewWorker(r.Context(), cmd.Ref, cmd.Account, v.Session)
	if checkErr != nil || current != snap {
		row, err = svc.SettleProjectSessionReviewDelivery(context.WithoutCancel(r.Context()), cmd.Root, v.RequestID, "unknown", "worker changed before delivery")
	} else {
		deliver := h.ProjectSessionReviewDeliver
		if deliver == nil {
			deliver = h.AppContext.DeliverProjectSessionReview
		}
		deliveryCtx := context.WithValue(r.Context(), remoteReviewDeliveryContextKey{}, true)
		state, deliveryErr := deliver(deliveryCtx, cmd.Root, v.Session, snap.TaskID, node, v.RequestID, projectSessionReviewRequestBody(v.RequestID, strings.TrimSpace(v.Input)))
		last := ""
		if deliveryErr != nil || (state != "submitted" && state != "delivered") {
			state = "unknown"
			last = "delivery outcome requires verification"
		}
		row, err = svc.SettleProjectSessionReviewDelivery(context.WithoutCancel(r.Context()), cmd.Root, v.RequestID, state, last)
	}
	if err != nil {
		respondError(w, http.StatusConflict, err)
		return
	}
	respondJSON(w, http.StatusOK, mindfs.ProjectSessionReviewDeliveryProofFromRow(row))
}
