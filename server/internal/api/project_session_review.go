package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/mindfs"
	"mindfs/server/internal/session"
)

// projectSessionReviewSenderRole marks the review request inside the target
// session so no downstream turn can mistake it for user text or a task event.
const projectSessionReviewSenderRole = "project_review"

// WriteProjectSessionReviewForTurn is wired by the controller into its own
// Kanban service. The live turn, source binding, account and both project
// bindings are server-owned; the tool supplies only node, root, the exact
// session ID and the request text. Remote delivery uses a dedicated bridge
// restricted to explicitly associated workers in the same project. An
// unresolved or ambiguous alias is never treated as "this node".
func (h *HTTPHandler) WriteProjectSessionReviewForTurn(ctx context.Context, turn *mindfs.ProjectContextTurn, write mindfs.ProjectSessionReviewWrite, messageID string, sourceReadCheck func(context.Context) error) ([]byte, error) {
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil || sourceReadCheck == nil ||
		h.ProjectRefs == nil || h.AgentRouter == nil || h.AppContext.Auth == nil ||
		!h.NodeRole.IsController() {
		return nil, errors.New("project session review authority unavailable")
	}
	svc := h.AppContext.Kanban
	recheck := h.ProjectSessionReviewRecheck
	deliver := h.ProjectSessionReviewDeliver
	receiptProbe := h.ProjectSessionReviewReceiptFunc
	if recheck == nil {
		return nil, errors.New("project session review authority unavailable")
	}
	if deliver == nil {
		deliver = h.AppContext.DeliverProjectSessionReview
	}
	if receiptProbe == nil {
		receiptProbe = h.AppContext.projectSessionReviewDeliveryReceipt
	}
	if err := svc.ValidateProjectSessionReviewSource(ctx, turn, "project_session_review"); err != nil {
		return nil, err
	}
	from, account := h.sessionLinkNode(), h.AppContext.RuntimeUserID()
	if from == "" || account == "" || turn.Ref.NodeID != from || turn.Ref.RootID != turn.RootID {
		return nil, errors.New("project source mismatch")
	}
	if turn.ContextKey != mindfs.ProjectMainContextKey || turn.TaskID != "" || strings.TrimSpace(turn.SessionKey) == "" {
		return nil, errors.New("project source mismatch")
	}
	user, err := h.AppContext.Auth.Get(account)
	if err != nil || user.Disabled {
		return nil, errors.New("account no longer active")
	}
	source, err := h.ProjectRefs.ResolveProjectRef(from, turn.RootID)
	if err != nil || source != turn.Ref {
		return nil, errors.New("source project binding changed")
	}
	node := strings.TrimSpace(write.Node)
	peer, ok := h.AgentRouter.SessionPeer(ctx, node)
	if !ok {
		return nil, fmt.Errorf("project review peer %q unresolved or ambiguous", node)
	}
	if peer.ID != from {
		return h.writeRemoteProjectSessionReview(ctx, turn, write, messageID, sourceReadCheck, peer)
	}
	root := strings.TrimSpace(write.Root)
	ref, err := h.ProjectRefs.ResolveProjectRef(peer.ID, root)
	if err != nil || ref.ProjectID == "" || ref.RootID != root || ref.RootInstance == "" || ref.Revision <= 0 {
		return nil, errors.New("target project unavailable")
	}
	main, found, err := svc.ResolveProjectContext(ctx, ref.RootID, ref.ProjectID, mindfs.ProjectMainContextKey)
	if err != nil || !found || main.Ref != ref || main.OwnerID == "" || main.SessionKey == "" {
		return nil, errors.New("target project main binding unavailable")
	}
	sessionKey := strings.TrimSpace(write.Session)
	manager, err := h.AppContext.GetSessionManager(ref.RootID)
	if err != nil {
		return nil, err
	}
	// The session is confirmed by its exact key in the root's session store.
	// A display name never resolves here, and a same-name different-ID session
	// is a different key that fails this lookup.
	target, err := manager.GetMeta(ctx, sessionKey)
	if err != nil || target == nil || target.Key != sessionKey || target.Type != session.TypeChat ||
		target.ParentSessionKey != "" || target.ArchivedAt != nil || target.ClosedAt != nil {
		return nil, errors.New("project review target is not an open session with that exact ID")
	}
	taskID := strings.TrimSpace(target.TaskID)
	var worker mindfs.RunflowNode
	boundTask, boundNode, foundWorker, activeWorker, bindErr := svc.ProjectSessionReviewWorkerBinding(ctx, root, sessionKey)
	if bindErr != nil {
		return nil, bindErr
	}
	if taskID != "" {
		if !foundWorker || !activeWorker || boundTask != taskID {
			return nil, errors.New("project review target is not the current managed worker session")
		}
		worker = boundNode
	} else if foundWorker {
		if !activeWorker {
			return nil, errors.New("project review target has a retired worker binding")
		}
		taskID, worker = boundTask, boundNode
	}
	if taskID != "" {
		if turn.Ref != ref {
			return nil, errors.New("worker project review must originate from the same project")
		}
		store, err := svc.TaskStoreForRoot(root)
		if err != nil {
			return nil, err
		}
		run, err := store.RunflowByID(ctx, worker.RunID)
		if err != nil || run == nil {
			return nil, errors.New("worker run unavailable")
		}
		if files, err := workflowWorkerFiles(run, worker.NodeID); err != nil || files != nil {
			return nil, errors.New("worker has no managed reply channel")
		}
	}
	if strings.TrimSpace(write.Input) == "" || len(write.Input) > mindfs.ProjectSessionReviewMaxBody {
		return nil, errors.New("project session review: review request text missing or too large")
	}
	requestID := projectSessionReviewRequestID(ref.NodeID, ref.ProjectID, messageID)
	req := actionclass.Request{
		Actor:  actionclass.ManagedActor{UserID: account, Role: actionclass.RoleRouter, NodeID: from, RootID: turn.RootID, SessionKey: turn.SessionKey, Source: actionclass.SourceManagedToken, Resolved: true},
		Action: actionclass.ActionSessionSend,
		Target: actionclass.Target{ActionID: requestID, ProjectRef: ref, NodeID: peer.ID, RootID: root, SessionKey: sessionKey, State: actionclass.TargetActive},
	}
	authorize := func(check context.Context) error {
		if err := svc.ValidateProjectSessionReviewSource(check, turn, "project_session_review"); err != nil {
			return err
		}
		current, err := h.ProjectRefs.ResolveProjectRef(from, turn.RootID)
		if err != nil || current != turn.Ref {
			return errors.New("source project binding changed")
		}
		if err := sourceReadCheck(check); err != nil {
			return err
		}
		currentMain, found, err := svc.ResolveProjectContext(check, ref.RootID, ref.ProjectID, mindfs.ProjectMainContextKey)
		if err != nil || !found || currentMain != main {
			return errors.New("target project main binding changed")
		}
		if taskID != "" {
			current, active := h.activeReviewWorker(check, root, taskID, sessionKey)
			if !active || !sameReviewWorker(worker, current) {
				return errors.New("project review target worker binding changed")
			}
		}
		return recheck(check, req)
	}
	if err := authorize(ctx); err != nil {
		return nil, err
	}
	row, _, err := svc.RegisterProjectSessionReview(ctx, mindfs.ProjectSessionReviewRequest{
		RequestID: requestID, AccountID: account, NodeID: ref.NodeID, RootID: ref.RootID,
		ProjectID: ref.ProjectID, SessionKey: sessionKey, ProjectRootInstance: ref.RootInstance,
		ProjectRevision: ref.Revision, ProjectOwnerID: main.OwnerID, ProjectMainSessionKey: main.SessionKey,
		TaskID: taskID, WorkerRunID: worker.RunID,
		WorkerNodeID: worker.ID, ExecutionGen: worker.ExecutionGen, BindingVersion: worker.BindingVersion,
		Input: strings.TrimSpace(write.Input),
	})
	if err != nil {
		return nil, err
	}
	delivery := ""
	// Busy/closed attempts leave delivery_state empty and are safe to retry
	// under the same request ID. An asynchronous submission settles as
	// "submitted", never as delivered; only a confirmed receipt promotes it.
	// A durable "unknown" state is never replayed. The reported delivery phase
	// always comes from the actual settlement read-back, so persistence and the
	// response agree even when a concurrent reply or a confirmed receipt
	// changed the row in between.
	if row.DeliveryState == "" && row.RepliedAt == "" {
		claimedRow, claimed, claimErr := svc.ClaimProjectSessionReviewDelivery(ctx, ref.RootID, requestID)
		if claimErr != nil {
			return nil, claimErr
		}
		row = claimedRow
		if !claimed {
			delivery = reviewDeliveryLabel(row)
		} else {
			state, derr := deliver(ctx, ref.RootID, sessionKey, taskID, worker, requestID,
				projectSessionReviewRequestBody(requestID, strings.TrimSpace(write.Input)))
			if derr != nil {
				if !errors.Is(derr, session.ErrDeliveryOutcomeUnknown) {
					// Errors before the delivery subsystem reports an uncertain side
					// effect are known failures; leave the row registered and retryable.
					if err := svc.ReleaseProjectSessionReviewDelivery(ctx, ref.RootID, requestID); err != nil {
						return nil, err
					}
					return nil, derr
				}
				if row, err = svc.SettleProjectSessionReviewDelivery(ctx, ref.RootID, requestID, "unknown", derr.Error()); err != nil {
					return nil, err
				}
				delivery = reviewDeliveryLabel(row)
			} else {
				switch state {
				case "delivered", "submitted":
					if row, err = svc.SettleProjectSessionReviewDelivery(ctx, ref.RootID, requestID, state, ""); err != nil {
						return nil, err
					}
					delivery = reviewDeliveryLabel(row)
				default: // busy / closed keep the request registered; a later retry may deliver it.
					if state != "busy" && state != "closed" {
						_ = svc.ReleaseProjectSessionReviewDelivery(ctx, ref.RootID, requestID)
						return nil, fmt.Errorf("project session review: unexpected delivery state %q", state)
					}
					if err := svc.ReleaseProjectSessionReviewDelivery(ctx, ref.RootID, requestID); err != nil {
						return nil, err
					}
					row.DeliveryState = ""
					delivery = state
				}
			}
		}
	} else if row.DeliveryState == "submitted" && row.RepliedAt == "" {
		// Promotion probe: read only the durable receipt, never inject again.
		// A confirmed receipt promotes to delivered; a still-running turn keeps
		// submitted; an uncertain outcome settles unknown; no receipt keeps
		// submitted — the request is never re-delivered under any outcome here.
		state, found, perr := receiptProbe(ctx, ref.RootID, sessionKey, requestID)
		switch {
		case errors.Is(perr, session.ErrDeliveryOutcomeUnknown):
			if row, err = svc.SettleProjectSessionReviewDelivery(ctx, ref.RootID, requestID, "unknown", perr.Error()); err != nil {
				return nil, err
			}
			delivery = reviewDeliveryLabel(row)
		case perr != nil:
			return nil, perr
		case found && state == "delivered":
			if row, err = svc.SettleProjectSessionReviewDelivery(ctx, ref.RootID, requestID, "delivered", ""); err != nil {
				return nil, err
			}
			delivery = reviewDeliveryLabel(row)
		default:
			delivery = "submitted"
		}
	} else {
		// A replay never re-delivers an established outcome.
		delivery = reviewDeliveryLabel(row)
	}
	out, err := json.Marshal(projectSessionReviewReceipt{
		RequestID:  row.RequestID,
		State:      reviewStateLabel(row),
		NodeID:     row.NodeID,
		RootID:     row.RootID,
		ProjectID:  row.ProjectID,
		SessionID:  row.SessionKey,
		Delivery:   delivery,
		Registered: true,
		ReplyState: reviewReplyLabel(row),
		Execution:  "unknown",
		LastError:  row.LastError,
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func projectSessionReviewRequestID(nodeID, projectID, messageID string) string {
	data, _ := json.Marshal([]string{"project-session-review", nodeID, projectID, messageID})
	return "psr:" + fmt.Sprintf("%x", sha256.Sum256(data))
}

func reviewStateLabel(row mindfs.ProjectSessionReview) string {
	switch {
	case row.RepliedAt != "":
		return "replied"
	case row.DeliveryState == "unknown":
		return "delivery_unknown"
	case row.DeliveryState == "dispatching":
		return "delivery_unknown"
	case row.DeliveryState == "delivered":
		return "delivered"
	case row.DeliveryState == "submitted":
		return "submitted"
	default:
		return "registered"
	}
}

func reviewReplyLabel(row mindfs.ProjectSessionReview) string {
	if row.RepliedAt != "" {
		return "received"
	}
	return "none"
}

// reviewDeliveryLabel reports the delivery phase actually persisted on the
// row, so the receipt's delivery field and the queryable state can never
// disagree. busy/closed are transient attempt outcomes and keep their own
// labels at the call site.
func reviewDeliveryLabel(row mindfs.ProjectSessionReview) string {
	switch row.DeliveryState {
	case "delivered":
		return "delivered"
	case "submitted":
		return "submitted"
	case "unknown":
		return "unknown"
	case "dispatching":
		return "unknown"
	default:
		return "registered"
	}
}

// projectSessionReviewDeliveryReceipt reads only the durable delivery receipt,
// without any injection side effect. It reports "delivered" when the receipt
// confirms completion, "submitted" when a started turn is still running,
// ErrDeliveryOutcomeUnknown when a side effect exists but the outcome cannot be
// established, and found=false when no receipt exists yet. This is the only
// probe a replay may use: a submitted request is never re-delivered, only
// promoted when a later receipt confirms delivery.
func (s *AppContext) projectSessionReviewDeliveryReceipt(ctx context.Context, rootID, sessionKey, requestID string) (string, bool, error) {
	m, err := s.GetSessionManager(rootID)
	if err != nil {
		return "", false, err
	}
	receipt, found, err := m.GetDelivery(ctx, sessionKey, uiDeliveryID(requestID))
	if err != nil || !found {
		return "", found, err
	}
	switch receipt.State {
	case session.DeliveryStateCompleted:
		return "delivered", true, nil
	case session.DeliveryStateStarted:
		hub := s.GetSessionStreamHub()
		if outcome, ok := hub.WaitTurn(ctx, rootID, sessionKey, requestID, 0); ok && !terminalTurnStatus(outcome.Status) {
			return "submitted", true, nil
		}
	}
	return "", true, session.ErrDeliveryOutcomeUnknown
}

// handleProjectSessionReviewReply ingests one review return from the reviewed
// ordinary session. The origin is the server-derived caller identity — never
// the request body — so a reply from another session, account or node is
// rejected before anything is correlated. The reply lands as sourced external
// material and wakes the project main dialog once per request number.
func (h *HTTPHandler) handleProjectSessionReviewReply(w http.ResponseWriter, r *http.Request) {
	if h == nil {
		respondError(w, http.StatusServiceUnavailable, errors.New("project session review unavailable"))
		return
	}
	identity, ok := h.localAgentCaller(w, r)
	if !ok {
		return
	}
	worker := identity.Role == agentgw.RoleWorker && identity.TaskID != ""
	chat := identity.Role == agentgw.RoleChat && identity.TaskID == "" && identity.RunflowID == "" && identity.RunflowNodeID == ""
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil || h.AppContext.Auth == nil ||
		identity.UserID == "" || identity.RootID == "" || identity.NodeName != h.NodeName || identity.RootID != strings.TrimSpace(identity.RootID) ||
		(!chat && !worker) || identity.SessionKey == "" ||
		identity.UserID != h.AppContext.RuntimeUserID() || h.sessionLinkNode() == "" {
		respondError(w, http.StatusForbidden, errors.New("project session review: reply requires the original session caller"))
		return
	}
	user, err := h.AppContext.Auth.Get(identity.UserID)
	if err != nil || user.Disabled {
		respondError(w, http.StatusForbidden, errors.New("project session review: caller account is inactive"))
		return
	}
	if r.ContentLength > int64(mindfs.ProjectSessionReviewMaxBody+4096) {
		respondError(w, http.StatusRequestEntityTooLarge, errors.New("project session review: reply too large"))
		return
	}
	limited := http.MaxBytesReader(w, r.Body, mindfs.ProjectSessionReviewMaxBody+4096)
	defer limited.Close()
	r.Body = limited
	// Continue with the identity-bound project store only after authorization.
	svc := h.AppContext.Kanban
	if svc == nil {
		respondError(w, http.StatusServiceUnavailable, errors.New("project session review unavailable"))
		return
	}
	var in struct {
		RequestID string `json:"request_id"`
		Reply     string `json:"reply"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		respondError(w, http.StatusBadRequest, errors.New("invalid project session review reply"))
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		respondError(w, http.StatusBadRequest, errors.New("invalid project session review reply"))
		return
	}
	in.RequestID = strings.TrimSpace(in.RequestID)
	if in.RequestID == "" || len(in.RequestID) > 128 || strings.TrimSpace(in.Reply) == "" ||
		len(strings.TrimSpace(in.Reply)) > mindfs.ProjectSessionReviewMaxBody {
		respondError(w, http.StatusBadRequest, errors.New("project session review: request number and bounded reply required"))
		return
	}
	if existing, lookupErr := svc.GetProjectSessionReview(r.Context(), identity.RootID, in.RequestID); lookupErr == nil && existing.RemoteRoute != nil {
		h.forwardRemoteProjectReviewReply(w, r, identity, existing, strings.TrimSpace(in.Reply))
		return
	}
	row, created, err := svc.RecordProjectSessionReviewReply(r.Context(), identity.RootID, mindfs.ProjectSessionReviewReply{
		RequestID: in.RequestID, AccountID: identity.UserID, NodeID: h.sessionLinkNode(),
		SessionKey: identity.SessionKey, TaskID: identity.TaskID, Body: strings.TrimSpace(in.Reply),
	})
	switch {
	case errors.Is(err, mindfs.ErrProjectSessionReviewNotFound):
		respondError(w, http.StatusNotFound, err)
	case errors.Is(err, mindfs.ErrProjectSessionReviewOriginMismatch):
		respondError(w, http.StatusForbidden, err)
	case errors.Is(err, mindfs.ErrProjectSessionReviewConflict):
		respondError(w, http.StatusConflict, err)
	case errors.Is(err, mindfs.ErrProjectSessionReviewNotDispatched):
		respondError(w, http.StatusConflict, err)
	case err != nil:
		respondError(w, http.StatusBadRequest, err)
	default:
		respondJSON(w, http.StatusAccepted, map[string]any{
			"request_id":      row.RequestID,
			"state":           reviewStateLabel(row),
			"reply_received":  row.RepliedAt != "",
			"wake_dispatched": created,
			"execution":       "unknown",
		})
	}
}
