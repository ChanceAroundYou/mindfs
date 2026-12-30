package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

// projectSessionReviewSenderRole marks the review request inside the target
// session so no downstream turn can mistake it for user text or a task event.
const projectSessionReviewSenderRole = "project_review"

// WriteProjectSessionReviewForTurn is wired by the controller into its own
// Kanban service. The live turn, source binding, account and both project
// bindings are server-owned; the tool supplies only node, root, the exact
// session ID and the request text. This round delivers to the local node only:
// a peer that resolves to another node is rejected, and an unresolved or
// ambiguous alias is rejected distinctly — never treated as "this node".
func (h *HTTPHandler) WriteProjectSessionReviewForTurn(ctx context.Context, turn *kanban.ProjectContextTurn, write kanban.ProjectSessionReviewWrite, messageID string, sourceReadCheck func(context.Context) error) ([]byte, error) {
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
	if turn.ContextKey != kanban.ProjectMainContextKey || turn.TaskID != "" || strings.TrimSpace(turn.SessionKey) == "" {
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
		return nil, fmt.Errorf("project review peer %q is remote; cross-node review delivery is not available this round", peer.Name)
	}
	root := strings.TrimSpace(write.Root)
	ref, err := h.ProjectRefs.ResolveProjectRef(peer.ID, root)
	if err != nil || ref.ProjectID == "" || ref.RootID != root || ref.RootInstance == "" || ref.Revision <= 0 {
		return nil, errors.New("target project unavailable")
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
		target.TaskID != "" || target.ParentSessionKey != "" || target.ArchivedAt != nil || target.ClosedAt != nil {
		return nil, errors.New("project review target is not an open ordinary session with that exact ID")
	}
	if strings.TrimSpace(write.Input) == "" || len(write.Input) > kanban.ProjectSessionReviewMaxBody {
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
		return recheck(check, req)
	}
	if err := authorize(ctx); err != nil {
		return nil, err
	}
	row, created, err := svc.RegisterProjectSessionReview(ctx, kanban.ProjectSessionReviewRequest{
		RequestID: requestID, AccountID: account, NodeID: ref.NodeID, RootID: ref.RootID,
		ProjectID: ref.ProjectID, SessionKey: sessionKey, Input: strings.TrimSpace(write.Input),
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
	if created || (row.DeliveryState == "" && row.RepliedAt == "") {
		state, derr := deliver(ctx, ref.RootID, sessionKey, requestID, projectSessionReviewRequestBody(requestID, strings.TrimSpace(write.Input)))
		if derr != nil {
			if !errors.Is(derr, session.ErrDeliveryOutcomeUnknown) {
				// Errors before the delivery subsystem reports an uncertain side
				// effect are known failures; leave the row registered and retryable.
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
					return nil, fmt.Errorf("project session review: unexpected delivery state %q", state)
				}
				delivery = state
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

type projectSessionReviewReceipt struct {
	RequestID  string `json:"request_id"`
	State      string `json:"state"`
	NodeID     string `json:"node_id"`
	RootID     string `json:"root_id"`
	ProjectID  string `json:"project_id"`
	SessionID  string `json:"session_id"`
	Delivery   string `json:"delivery,omitempty"`
	Registered bool   `json:"registered"`
	ReplyState string `json:"reply_state"`
	Execution  string `json:"execution"`
	LastError  string `json:"last_error,omitempty"`
}

// projectSessionReviewRequestID scopes a stable request number per (node,
// project, dialog message): retries of the same user message keep one request
// number, and a different message mints a new one. The "psr:" namespace keeps
// review numbers distinct from peer-intake keys.
func projectSessionReviewRequestID(nodeID, projectID, messageID string) string {
	data, _ := json.Marshal([]string{"project-session-review", nodeID, projectID, messageID})
	return "psr:" + fmt.Sprintf("%x", sha256.Sum256(data))
}

func reviewStateLabel(row kanban.ProjectSessionReview) string {
	switch {
	case row.RepliedAt != "":
		return "replied"
	case row.DeliveryState == "unknown":
		return "delivery_unknown"
	case row.DeliveryState == "delivered":
		return "delivered"
	case row.DeliveryState == "submitted":
		return "submitted"
	default:
		return "registered"
	}
}

func reviewReplyLabel(row kanban.ProjectSessionReview) string {
	if row.RepliedAt != "" {
		return "received"
	}
	return "none"
}

// reviewDeliveryLabel reports the delivery phase actually persisted on the
// row, so the receipt's delivery field and the queryable state can never
// disagree. busy/closed are transient attempt outcomes and keep their own
// labels at the call site.
func reviewDeliveryLabel(row kanban.ProjectSessionReview) string {
	switch row.DeliveryState {
	case "delivered":
		return "delivered"
	case "submitted":
		return "submitted"
	case "unknown":
		return "unknown"
	default:
		return "registered"
	}
}

// projectSessionReviewRequestBody frames the request inside the target session.
// It carries the request number and the exact reply command so the reviewed
// session can discover the correct usage, and states that the request adds no
// authority and the reply is not an approval or proof.
func projectSessionReviewRequestBody(requestID, input string) string {
	return "[MINDFS_PROJECT_REVIEW] 项目审阅请求 " + requestID +
		"。请审阅以下候选改动并回传带文件或测试依据的建议。此请求不新增授权；你的回复是外部资料，不构成审批或执行证明。" +
		"回信方式：mindfs project review-reply --request " + requestID + " --reply <回复内容>（只有本会话可以回信，必须携带原请求号；不支持跨节点回信）。\n" +
		"--- 审阅请求原文 ---\n" + input + "\n--- 请求结束 ---"
}

// DeliverProjectSessionReview injects one review request into an ordinary
// session on this node, reusing the task-wake delivery primitives: the durable
// delivery receipt keeps retries from injecting twice, an unknown outcome keeps
// the original request number, and a busy session stays registered for a later
// retry. Returns "delivered" (a durable receipt confirms completion),
// "submitted" (asynchronous injection started, not yet confirmed), "busy",
// "closed" or an error (ErrDeliveryOutcomeUnknown when the outcome cannot be
// established). A submitted result is never counted as delivered.
func (s *AppContext) DeliverProjectSessionReview(ctx context.Context, rootID, sessionKey, requestID, body string) (string, error) {
	if rootID == "" || sessionKey == "" || requestID == "" || body == "" {
		return "", errors.New("project session review: incomplete delivery identity")
	}
	receiptState, found, err := s.projectSessionReviewDeliveryReceipt(ctx, rootID, sessionKey, requestID)
	if err != nil {
		return "", err
	}
	if found {
		// 已有副作用：只承认据确认的结果，不明结果保留原请求号，不生成新号重放。
		switch receiptState {
		case "delivered":
			return "delivered", nil
		case "submitted":
			return "submitted", nil
		default:
			return "", session.ErrDeliveryOutcomeUnknown
		}
	}
	hub := s.GetSessionStreamHub()
	if outcome, ok := hub.WaitTurn(ctx, rootID, sessionKey, requestID, 0); ok && !terminalTurnStatus(outcome.Status) {
		return "submitted", nil
	}
	hub.mu.RLock()
	state := hub.pendingSessions[sessionKey]
	busy := state != nil && (state.Active || state.QueueFrozen || len(state.Queue) > 0)
	hub.mu.RUnlock()
	if busy {
		return "busy", nil
	}
	m, err := s.GetSessionManager(rootID)
	if err != nil {
		return "", err
	}
	cur, _, err := m.GetWindow(ctx, sessionKey, 0, 8, 8)
	if err != nil {
		return "", err
	}
	if cur == nil || cur.Key != sessionKey || cur.Type != session.TypeChat || cur.TaskID != "" ||
		cur.ParentSessionKey != "" || cur.ClosedAt != nil || cur.ArchivedAt != nil {
		return "closed", nil
	}
	if cur.Aux.AskUserWaiting || cur.Aux.ApprovalWaiting {
		return "busy", nil
	}
	name := session.InferAgentFromSession(cur)
	if name == "" || s.Agents == nil {
		return "", errors.New("project session review: session agent unavailable")
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if !hub.reserveTaskWake(rootID, sessionKey, cur.Name) {
		return "busy", nil
	}
	sender := &session.ExchangeSender{FromRole: projectSessionReviewSenderRole, FromNode: s.runtimeContext.NodeName, FromRootID: rootID, HopDepth: 1}
	job := sessionMessageJob{
		RootID: rootID, Key: sessionKey, RequestID: requestID, SessionType: cur.Type, SessionName: cur.Name,
		RuntimeRootPath: sessionRuntimeRootPath(cur), ClientCtx: parseClientContext(nil, rootID), Sender: sender,
		User: PendingUserMessage{
			Agent: name, Model: cur.Model, Mode: session.InferModeFromSession(cur),
			Effort: session.InferEffortFromSession(cur), FastService: session.InferFastServiceFromSession(cur),
			PlanMode: cur.PlanMode, Content: body, Timestamp: time.Now().UTC(), Sender: sender,
		},
	}
	hub.RegisterTurn(rootID, sessionKey, requestID, false)
	ws := &WSHandler{AppContext: s}
	go func() {
		ws.runSessionMessage(job)
	}()
	return "submitted", nil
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
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil || h.AppContext.Auth == nil ||
		identity.UserID == "" || identity.RootID == "" || identity.NodeName != h.NodeName || identity.RootID != strings.TrimSpace(identity.RootID) ||
		identity.Role != agentgw.RoleChat || identity.SessionKey == "" ||
		identity.TaskID != "" || identity.RunflowID != "" || identity.RunflowNodeID != "" ||
		identity.UserID != h.AppContext.RuntimeUserID() || h.sessionLinkNode() == "" {
		respondError(w, http.StatusForbidden, errors.New("project session review: reply requires an ordinary session caller"))
		return
	}
	user, err := h.AppContext.Auth.Get(identity.UserID)
	if err != nil || user.Disabled {
		respondError(w, http.StatusForbidden, errors.New("project session review: caller account is inactive"))
		return
	}
	if r.ContentLength > int64(kanban.ProjectSessionReviewMaxBody+4096) {
		respondError(w, http.StatusRequestEntityTooLarge, errors.New("project session review: reply too large"))
		return
	}
	limited := http.MaxBytesReader(w, r.Body, kanban.ProjectSessionReviewMaxBody+4096)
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
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		respondError(w, http.StatusBadRequest, errors.New("invalid project session review reply"))
		return
	}
	in.RequestID = strings.TrimSpace(in.RequestID)
	if in.RequestID == "" || len(in.RequestID) > 128 || strings.TrimSpace(in.Reply) == "" ||
		len(strings.TrimSpace(in.Reply)) > kanban.ProjectSessionReviewMaxBody {
		respondError(w, http.StatusBadRequest, errors.New("project session review: request number and bounded reply required"))
		return
	}
	row, created, err := svc.RecordProjectSessionReviewReply(r.Context(), identity.RootID, kanban.ProjectSessionReviewReply{
		RequestID: in.RequestID, AccountID: identity.UserID, NodeID: h.sessionLinkNode(),
		SessionKey: identity.SessionKey, Body: strings.TrimSpace(in.Reply),
	})
	switch {
	case errors.Is(err, kanban.ErrProjectSessionReviewNotFound):
		respondError(w, http.StatusNotFound, err)
	case errors.Is(err, kanban.ErrProjectSessionReviewOriginMismatch):
		respondError(w, http.StatusForbidden, err)
	case errors.Is(err, kanban.ErrProjectSessionReviewConflict):
		respondError(w, http.StatusConflict, err)
	case errors.Is(err, kanban.ErrProjectSessionReviewNotDispatched):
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
