package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/mindfs"
)

func (h *HTTPHandler) remoteReviewCommand(ctx context.Context, peer agentgw.Node, cmd projectPeerCommand, req actionclass.Request, check func(context.Context) error) ([]byte, error) {
	receipt, err := projectPeerIssue(h, cmd, req, check)
	if err != nil {
		return nil, err
	}
	cmd.Receipt = receipt
	data, err := json.Marshal(cmd)
	if err != nil {
		return nil, err
	}
	resp, err := h.AgentRouter.PostControllerProjectPeer(ctx, peer, cmd.Account, data, map[string]string{dispatchNodeTokenHeader: h.DispatchNodeToken, lifecycleOriginNodeHeaderName: h.sessionLinkNode()})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("project review peer failed: HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func (h *HTTPHandler) writeRemoteProjectSessionReview(ctx context.Context, turn *mindfs.ProjectContextTurn, write mindfs.ProjectSessionReviewWrite, messageID string, sourceCheck func(context.Context) error, peer agentgw.Node) ([]byte, error) {
	svc := h.AppContext.Kanban
	from, account := h.sessionLinkNode(), h.AppContext.RuntimeUserID()
	if !h.DispatchRemoteEnabled || h.DispatchNodeToken == "" || peer.Role != "worker" && peer.Role != "edge" || strings.TrimSpace(write.Input) == "" || len(write.Input) > mindfs.ProjectSessionReviewMaxBody || strings.TrimSpace(write.Session) == "" || write.Session != strings.TrimSpace(write.Session) {
		return nil, errors.New("project review peer unavailable")
	}
	target, err := h.ProjectRefs.ResolveProjectRef(peer.ID, strings.TrimSpace(write.Root))
	if err != nil || target.NodeID != peer.ID || target.RootID != write.Root || target.ProjectID == "" || target.ProjectID != turn.Ref.ProjectID || target.RootInstance == "" || target.Revision <= 0 {
		return nil, errors.New("target project mapping unavailable")
	}
	main, ok, err := svc.ResolveProjectContext(ctx, turn.RootID, turn.ProjectID, mindfs.ProjectMainContextKey)
	if err != nil || !ok || main.Ref != turn.Ref || main.OwnerID != turn.OwnerID || main.SessionKey != turn.SessionKey {
		return nil, errors.New("source project binding changed")
	}
	origin, err := svc.ResolveProjectSessionReviewOriginMessage(ctx, turn.RootID, messageID)
	if err != nil {
		return nil, err
	}
	route := &mindfs.ProjectSessionReviewRemoteRoute{OriginRef: turn.Ref, TargetRef: target, OwnerID: main.OwnerID, MainSessionKey: main.SessionKey, MessageType: origin.MessageType, OriginalDialogMessageID: origin.DialogMessageID, InboxRequestID: origin.InboxRequestID}
	requestID := projectSessionReviewRequestID(from, turn.ProjectID, messageID)
	req, authorize := h.reviewPeerAuthority(turn, peer, route, requestID, write.Session, "project_session_review", sourceCheck)
	if err = authorize(ctx); err != nil {
		return nil, err
	}
	if existing, lookupErr := svc.GetProjectSessionReview(ctx, turn.RootID, requestID); lookupErr == nil {
		inputHash := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimSpace(write.Input))))
		if existing.RemoteRoute == nil || *existing.RemoteRoute != *route || existing.AccountID != account || existing.SessionKey != write.Session || existing.InputHash != inputHash {
			return nil, mindfs.ErrProjectSessionReviewConflict
		}
		peerDelivery := h.probeReviewDelivery(ctx, peer, existing, req, authorize)
		return json.Marshal(projectSessionReviewReceipt{RequestID: existing.RequestID, State: reviewStateLabel(existing), NodeID: target.NodeID, RootID: target.RootID, ProjectID: target.ProjectID, SessionID: existing.SessionKey, Delivery: reviewDeliveryLabel(existing), PeerDelivery: peerDelivery, Registered: true, ReplyState: reviewReplyLabel(existing), Execution: "unknown", LastError: existing.LastError})
	} else if !errors.Is(lookupErr, mindfs.ErrProjectSessionReviewNotFound) {
		return nil, lookupErr
	}
	cmd := projectPeerCommand{Target: peer.ID, Account: account, Root: target.RootID, Action: agentgw.ActionProjectRouterStatus, Ref: target, Review: &projectPeerReview{Operation: "snapshot", Session: write.Session}}
	raw, err := h.remoteReviewCommand(ctx, peer, cmd, req, authorize)
	if err != nil {
		return nil, err
	}
	var snap projectReviewWorkerSnapshot
	if json.Unmarshal(raw, &snap) != nil || snap.TaskID == "" || snap.RunID == "" || snap.WorkerNodeID == "" || snap.SessionKey != write.Session {
		return nil, errors.New("invalid worker snapshot")
	}
	row, created, err := svc.RegisterProjectSessionReview(ctx, mindfs.ProjectSessionReviewRequest{RequestID: requestID, AccountID: account, NodeID: from, RootID: turn.RootID, ProjectID: turn.ProjectID, SessionKey: snap.SessionKey, ProjectRootInstance: turn.Ref.RootInstance, ProjectRevision: turn.Ref.Revision, ProjectOwnerID: main.OwnerID, ProjectMainSessionKey: main.SessionKey, TaskID: snap.TaskID, WorkerRunID: snap.RunID, WorkerNodeID: snap.WorkerNodeID, ExecutionGen: snap.ExecutionGen, BindingVersion: snap.BindingVersion, Input: strings.TrimSpace(write.Input), RemoteRoute: route})
	if err != nil {
		return nil, err
	}
	if created && row.DeliveryState == "" && row.RepliedAt == "" {
		row, ok, err = svc.ClaimProjectSessionReviewDelivery(ctx, turn.RootID, requestID)
		if err != nil {
			return nil, err
		}
		if ok {
			cmd.Review = &projectPeerReview{Operation: "deliver", Session: write.Session, RequestID: requestID, Input: strings.TrimSpace(write.Input), Route: route, Snapshot: &snap}
			data, callErr := h.remoteReviewCommand(ctx, peer, cmd, req, authorize)
			var proof mindfs.ProjectSessionReviewDeliveryProof
			state := "unknown"
			last := "delivery outcome requires verification"
			if callErr == nil && json.Unmarshal(data, &proof) == nil && mindfs.ReviewDeliveryMatches(row, proof) && (proof.DeliveryState == "submitted" || proof.DeliveryState == "delivered") {
				state = proof.DeliveryState
				last = ""
			}
			row, err = svc.SettleProjectSessionReviewDelivery(context.WithoutCancel(ctx), turn.RootID, requestID, state, last)
			if err != nil {
				return nil, err
			}
		}
	}
	return json.Marshal(projectSessionReviewReceipt{RequestID: row.RequestID, State: reviewStateLabel(row), NodeID: target.NodeID, RootID: target.RootID, ProjectID: target.ProjectID, SessionID: row.SessionKey, Delivery: reviewDeliveryLabel(row), Registered: true, ReplyState: reviewReplyLabel(row), Execution: "unknown", LastError: row.LastError})
}

func (h *HTTPHandler) reviewPeerAuthority(turn *mindfs.ProjectContextTurn, peer agentgw.Node, route *mindfs.ProjectSessionReviewRemoteRoute, requestID, session, tool string, sourceCheck func(context.Context) error) (actionclass.Request, func(context.Context) error) {
	svc := h.AppContext.Kanban
	from, account, target := h.sessionLinkNode(), h.AppContext.RuntimeUserID(), route.TargetRef
	// The project owner is checked against its own authoritative project root;
	// the peer's same-project mapping and worker identity are checked separately.
	req := reviewOriginRequest(account, route, requestID, session)
	authorize := func(call context.Context) error {
		// Receipt verification arrives on a new HTTP context. Reattach only
		// the server-captured turn, then recheck that it is still active.
		call = mindfs.WithProjectContextTurn(call, turn)
		if err := svc.ValidateProjectSessionReviewSource(call, turn, tool); err != nil {
			return err
		}
		if !h.activePeerAccount(account) {
			return errors.New("account no longer active")
		}
		src, e := h.ProjectRefs.ResolveProjectRef(from, turn.RootID)
		if e != nil || src != turn.Ref {
			return errors.New("source project binding changed")
		}
		dst, e := h.ProjectRefs.ResolveProjectRef(peer.ID, target.RootID)
		if e != nil || dst != target {
			return errors.New("target project binding changed")
		}
		if sourceCheck != nil {
			if err := sourceCheck(call); err != nil {
				return err
			}
		}
		if err := svc.CheckProjectReviewOrigin(call, route, requestID); err != nil {
			return err
		}
		return h.ProjectSessionReviewRecheck(call, req)
	}

	return req, authorize
}

// ReadProjectReviewPeerDelivery works across turns without resubmitting the request.
func (h *HTTPHandler) ReadProjectReviewPeerDelivery(ctx context.Context, turn *mindfs.ProjectContextTurn, row mindfs.ProjectSessionReview) string {
	route := row.RemoteRoute
	if h == nil || !h.NodeRole.IsController() || h.AppContext == nil || h.AgentRouter == nil || h.ProjectRefs == nil || h.ProjectSessionReviewRecheck == nil || !h.DispatchRemoteEnabled || h.DispatchNodeToken == "" || route == nil || row.AccountID != h.AppContext.RuntimeUserID() || route.OriginRef != turn.Ref || route.OriginRef.NodeID != h.sessionLinkNode() || route.OwnerID != turn.OwnerID || route.MainSessionKey != turn.SessionKey {
		return "unavailable"
	}
	peer, ok := h.AgentRouter.SessionPeer(ctx, route.TargetRef.NodeID)
	if !ok || peer.ID != route.TargetRef.NodeID || (peer.Role != "worker" && peer.Role != "edge") {
		return "unavailable"
	}
	req, authorize := h.reviewPeerAuthority(turn, peer, route, row.RequestID, row.SessionKey, "project_session_review_status", nil)
	if authorize(ctx) != nil {
		return "unavailable"
	}
	return h.probeReviewDelivery(ctx, peer, row, req, authorize)
}

func (h *HTTPHandler) probeReviewDelivery(ctx context.Context, peer agentgw.Node, row mindfs.ProjectSessionReview, req actionclass.Request, authorize func(context.Context) error) string {
	target := row.RemoteRoute.TargetRef
	probe := projectPeerCommand{Target: peer.ID, Account: row.AccountID, Root: target.RootID, Action: agentgw.ActionProjectRouterStatus, Ref: target, Review: &projectPeerReview{Operation: "status", Session: row.SessionKey, RequestID: row.RequestID}}
	raw, err := h.remoteReviewCommand(ctx, peer, probe, req, authorize)
	var proof mindfs.ProjectSessionReviewDeliveryProof
	if err != nil || json.Unmarshal(raw, &proof) != nil || !mindfs.ReviewDeliveryMatches(row, proof) || authorize(ctx) != nil {
		return "unavailable"
	}
	switch proof.DeliveryState {
	case "":
		return "registered"
	case "submitted", "delivered":
		return proof.DeliveryState
	default:
		return "delivery_unknown"
	}
}

func reviewOriginRequest(account string, route *mindfs.ProjectSessionReviewRemoteRoute, requestID, session string) actionclass.Request {
	from := route.OriginRef.NodeID
	return actionclass.Request{Actor: actionclass.ManagedActor{UserID: account, Role: actionclass.RoleRouter, NodeID: from, RootID: route.OriginRef.RootID, SessionKey: route.MainSessionKey, Source: actionclass.SourceManagedToken, Resolved: true}, Action: actionclass.ActionSessionSend, Target: actionclass.Target{ActionID: requestID, ProjectRef: route.OriginRef, NodeID: from, RootID: route.OriginRef.RootID, SessionKey: session, State: actionclass.TargetActive}}
}
