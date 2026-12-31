package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/session"
)

// CUSTOM(M2): /local/api/agent/sessions/* is the loopback gateway seam the mindfs
// CLI uses to reach session operations on this node or, with ?node=<name>, on a
// remote node through AgentRouter.DoNode. It never touches the external /api/*
// 403 boundary: every path is loopback-guarded + CLI-token-gated like the rest
// of /local/api/agent.

// handleLocalAgentSessions dispatches a session-domain request to the local
// in-process router or a remote node. Task 6 layers server-authoritative `sender`
// stamping and the 409 task-session guard onto the message POST here.
func (h *HTTPHandler) handleLocalAgentSessions(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.localAgentCaller(w, r)
	if !ok {
		return
	}
	targetNode := strings.TrimSpace(r.URL.Query().Get("node"))
	suffix := localAgentSessionSuffix(r)
	// Worker reports use the task inbox. A generic session message has no
	// authenticated request/reply binding, so it cannot authorize contacting
	// another session, even when a caller supplies a sender or confirmation.
	if identity.Role == agentgw.RoleWorker && sessionActionFor(r.Method, suffix) == agentgw.ActionSessionSend {
		writeLifecycleFailure(w, http.StatusForbidden, "worker_session_send_denied", "worker reports must use task message")
		return
	}
	isLocal := targetNode == "" || targetNode == strings.TrimSpace(h.NodeName) ||
		(strings.TrimSpace(h.NodeID) != "" && targetNode == strings.TrimSpace(h.NodeID))

	var peer agentgw.Node
	var linked bool
	var binding SessionLinkBinding
	// Registered names can differ from both the host name and the instance ID.
	// Resolve the route once and keep the same peer through delivery.
	if targetNode != "" && h.AcceptSessionLink != nil && identity.Role == agentgw.RoleChat &&
		(r.Method == http.MethodGet || sessionActionFor(r.Method, suffix) == agentgw.ActionSessionSend) {
		if !isLocal {
			if n, found := h.AgentRouter.SessionPeer(r.Context(), targetNode); found {
				peer = n
				isLocal = n.ID == h.sessionLinkNode()
			}
		}
		if isLocal {
			targetNode = h.NodeName
		} else if peer.ID != "" && r.Method == http.MethodPost {
			targetNode = peer.ID
		}
	}
	query, err := prepareLocalAgentSessionQuery(r.URL.RawQuery, suffix, isLocal, identity.RootID)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	if action := sessionActionFor(r.Method, suffix); action != agentgw.ActionRead {
		body, readErr := readLocalAgentBody(r)
		if readErr != nil {
			respondError(w, http.StatusBadRequest, readErr)
			return
		}
		targetRoot := identity.RootID
		if action == agentgw.ActionSessionSend {
			targetRoot, query, body, err = sessionSendTarget(r.URL.Query(), query, body, identity.RootID, isLocal)
			if err != nil {
				respondError(w, http.StatusBadRequest, err)
				return
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		meta := parseLocalAgentGovernanceMeta(r, body)
		pin := agentgw.PolicyInput{
			Caller:           identity,
			Action:           action,
			TargetNode:       targetNode,
			TargetRootID:     targetRoot,
			TargetTaskID:     identity.TaskID,
			TargetSessionKey: sessionKeyFromSuffix(suffix),
			Confirm:          meta.Confirm,
			Reason:           meta.Reason,
		}
		decision, allowed := h.enforceLocalAgentPolicy(w, r, pin, "session "+string(action), nil)
		if !allowed {
			return
		}
		linked = !isLocal && action == agentgw.ActionSessionSend && decision.MandateGeneration == 0 &&
			len(decision.Scopes) == 1 && decision.Scopes[0] == "session.send:"+pin.TargetSessionKey
		if linked && h.OutgoingSessionLink != nil {
			req, _ := h.localAgentActionRequest(r, pin)
			var valid bool
			binding, valid = h.OutgoingSessionLink(r.Context(), req)
			if !valid {
				writeLifecycleFailure(w, http.StatusForbidden, "session_link_denied", "sender or project changed before delivery")
				return
			}
		}
	}
	if isLocal {
		h.serveLocalAgentSessionLocal(w, r, suffix, query, identity)
		return
	}
	if h.AgentRouter == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("agent gateway router not available"))
		return
	}
	body, err := readLocalAgentBody(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	// 出站到远端节点前也要权威盖章：远端 /api handler 会按 sender 做任务会话
	// 隔离与防环判定，客户端自报的 hop_depth 一律不可信。
	body, err = h.stampAgentSessionSender(r, suffix, identity, body)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	if linked {
		h.postSessionLink(w, r, identity, peer, suffix, body, binding)
		return
	}
	path := "/api/sessions" + suffix
	if query != "" {
		path += "?" + query
	}
	resp, err := h.AgentRouter.DoNode(r.Context(), identity.UserID, targetNode, r.Method, path, body)
	h.writeAgentResponse(w, resp, err)
}

// session.send 的授权、转发和实际查找必须使用同一个目标根。发送人仍由
// stampAgentSessionSender 按受管身份填写，不能用目标根覆盖来源。
func sessionSendTarget(raw url.Values, query string, body []byte, callerRoot string, local bool) (string, string, []byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return "", "", nil, errInvalidRequest("session message requires a JSON object")
	}
	var root string
	for key, value := range fields {
		if strings.EqualFold(key, "session_link_projects") || strings.EqualFold(key, "session_link_target") || (strings.EqualFold(key, "sender") && key != "sender") {
			return "", "", nil, errInvalidRequest("unexpected session envelope")
		}
		if strings.EqualFold(key, "root_id") {
			if key != "root_id" || json.Unmarshal(value, &root) != nil {
				return "", "", nil, errInvalidRequest("invalid root_id")
			}
			root = strings.TrimSpace(root)
		}
	}
	for _, name := range []string{"root", "root_id"} {
		for _, value := range raw[name] {
			value = strings.TrimSpace(value)
			if value == "" {
				continue
			}
			if root != "" && value != root {
				return "", "", nil, errInvalidRequest("conflicting session message roots")
			}
			root = value
		}
	}
	if root == "" && local {
		root = strings.TrimSpace(callerRoot)
	}
	if root == "" {
		return "", "", nil, errInvalidRequest("session message target root required")
	}
	q, err := url.ParseQuery(query)
	if err != nil {
		return "", "", nil, errInvalidRequest("invalid query string")
	}
	q.Del("root_id")
	q.Set("root", root)
	fields["root_id"], _ = json.Marshal(root)
	body, err = json.Marshal(fields)
	return root, q.Encode(), body, err
}

// serveLocalAgentSessionLocal replays the request through the in-process router
// so local and remote dispatches share one code path (the real /api handlers).
func (h *HTTPHandler) serveLocalAgentSessionLocal(w http.ResponseWriter, r *http.Request, suffix, query string, identity agentgw.CallerIdentity) {
	body, err := readLocalAgentBody(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	body, err = defaultLocalAgentSessionBodyRoot(r, suffix, identity.RootID, body)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	body, err = h.stampAgentSessionSender(r, suffix, identity, body)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	path := "/api/sessions" + suffix
	if query != "" {
		path += "?" + query
	}
	req := httptest.NewRequest(r.Method, path, bytes.NewReader(body))
	req = req.WithContext(withoutChiRouteContext(r.Context()))
	req.RemoteAddr = r.RemoteAddr
	req.Host = r.Host
	for key, values := range r.Header {
		if strings.EqualFold(key, callerTokenHeaderName) {
			continue
		}
		for _, v := range values {
			req.Header.Add(key, v)
		}
	}
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	for key, values := range rec.Header() {
		for _, v := range values {
			w.Header().Add(key, v)
		}
	}
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

// localAgentSessionSuffix maps the gateway path back onto the data-plane
// /api/sessions suffix: "" for the collection and "/<key>/..." for a sub-path.
// Trailing slashes are stripped so /messages/ cannot bypass sender stamping,
// and /diagnose aliases /maintenance/diagnose per the gateway contract.
func localAgentSessionSuffix(r *http.Request) string {
	const marker = "/local/api/agent/sessions"
	rest := strings.TrimPrefix(r.URL.Path, marker)
	rest = strings.Trim(strings.TrimSpace(rest), "/")
	if rest == "" {
		return ""
	}
	if rest == "diagnose" {
		return "/maintenance/diagnose"
	}
	return "/" + rest
}

// sessionActionFor classifies a session-domain mutation for governance. GET is
// L0; unlisted mutations fall back to L2 (chat self-manages, worker confirms).
func sessionActionFor(method, suffix string) agentgw.ActionKind {
	if method == http.MethodGet || method == http.MethodHead {
		return agentgw.ActionRead
	}
	if method == http.MethodDelete {
		return agentgw.ActionSessionDelete
	}
	switch {
	case suffix == "":
		return agentgw.ActionSessionCreate
	case strings.HasSuffix(suffix, "/messages"):
		return agentgw.ActionSessionSend
	case strings.HasSuffix(suffix, "/repoint"):
		return agentgw.ActionSessionRepoint
	case strings.HasSuffix(suffix, "/compact"):
		return agentgw.ActionSessionCompact
	case strings.HasSuffix(suffix, "/archive"):
		return agentgw.ActionSessionArchive
	case suffix == "/fork":
		return agentgw.ActionSessionFork
	default:
		return agentgw.ActionSessionArchive
	}
}

func sessionKeyFromSuffix(suffix string) string {
	trimmed := strings.Trim(strings.TrimSpace(suffix), "/")
	if trimmed == "" || trimmed == "fork" {
		return ""
	}
	if idx := strings.Index(trimmed, "/"); idx >= 0 {
		return trimmed[:idx]
	}
	return trimmed
}

// prepareLocalAgentSessionQuery removes the gateway-only `node` parameter,
// defaults `root` from identity.RootID on local calls, and clamps wait slice
// `timeout <= 20s` before forwarding across relay tunnels.
func prepareLocalAgentSessionQuery(rawQuery, suffix string, isLocal bool, fallbackRoot string) (string, error) {
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "", errInvalidRequest("invalid query string")
	}
	q.Del("node")
	q.Del("confirm")
	q.Del("reason")
	if isLocal && strings.TrimSpace(q.Get("root")) == "" && strings.TrimSpace(fallbackRoot) != "" {
		q.Set("root", strings.TrimSpace(fallbackRoot))
	}
	if strings.HasSuffix(suffix, "/wait") {
		if raw := strings.TrimSpace(q.Get("timeout")); raw != "" {
			clamped, err := parseTurnWaitTimeout(raw)
			if err != nil {
				return "", err
			}
			q.Set("timeout", clamped.String())
		}
	}
	return q.Encode(), nil
}

// defaultLocalAgentSessionBodyRoot fills an omitted root_id in local JSON POST
// bodies from identity.RootID (create/messages/fork/repoint).
func defaultLocalAgentSessionBodyRoot(r *http.Request, suffix, fallbackRoot string, body []byte) ([]byte, error) {
	fallbackRoot = strings.TrimSpace(fallbackRoot)
	if r.Method != http.MethodPost || fallbackRoot == "" {
		return body, nil
	}
	if suffix != "" && suffix != "/fork" && !strings.HasSuffix(suffix, "/messages") && !strings.HasSuffix(suffix, "/repoint") {
		return body, nil
	}
	fields := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &fields); err != nil {
			return nil, errInvalidRequest("invalid json body")
		}
	}
	raw := strings.TrimSpace(string(fields["root_id"]))
	if raw == "" || raw == "null" || raw == `""` {
		encoded, err := json.Marshal(fallbackRoot)
		if err != nil {
			return nil, err
		}
		fields["root_id"] = encoded
		return json.Marshal(fields)
	}
	return body, nil
}

func readLocalAgentBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	return io.ReadAll(io.LimitReader(r.Body, localMaxBody))
}

// stampAgentSessionSender overwrites the `sender` envelope on a POST
// /sessions/{key}/messages body with the server-authoritative identity, so a
// model cannot forge its origin or reset the loop counter. hop_depth is always
// inboundHop + 1; the caller's reply_mode is preserved (async|wait). Every
// other gateway path is passed through untouched.
func (h *HTTPHandler) stampAgentSessionSender(r *http.Request, suffix string, identity agentgw.CallerIdentity, body []byte) ([]byte, error) {
	if r.Method != http.MethodPost || !strings.HasSuffix(suffix, "/messages") {
		return body, nil
	}
	fields := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &fields); err != nil {
			return nil, errInvalidRequest("invalid json body")
		}
	}
	replyMode := ""
	raw := strings.TrimSpace(string(fields["sender"]))
	if raw != "" && raw != "null" {
		var prior struct {
			ReplyMode string `json:"reply_mode"`
		}
		_ = json.Unmarshal(fields["sender"], &prior)
		replyMode = strings.TrimSpace(prior.ReplyMode)
	}
	hop := 0
	if h.CallerRegistry != nil {
		hop = h.CallerRegistry.SessionInboundHop(identity.SessionKey)
	}
	sender := &session.ExchangeSender{
		FromNode:       strings.TrimSpace(identity.NodeName),
		FromRootID:     strings.TrimSpace(identity.RootID),
		FromSessionKey: strings.TrimSpace(identity.SessionKey),
		FromAgent:      strings.TrimSpace(identity.Agent),
		FromRole:       string(identity.Role),
		FromTaskID:     strings.TrimSpace(identity.TaskID),
		HopDepth:       hop + 1,
		ReplyMode:      replyMode,
	}
	encoded, err := json.Marshal(sender)
	if err != nil {
		return nil, err
	}
	fields["sender"] = encoded
	return json.Marshal(fields)
}

type routeCtxStrip struct{ context.Context }

func (c routeCtxStrip) Value(key any) any {
	if key == chi.RouteCtxKey {
		return nil
	}
	return c.Context.Value(key)
}

func withoutChiRouteContext(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	return routeCtxStrip{ctx}
}

// WithoutChiRouteContext strips any chi routing context from ctx. Callers that
// re-enter a chi router (for example the agent gateway's in-process control-plane
// dispatcher serving h.Routes()) must use this: chi skips route matching when a
// RouteCtxKey is already present, so a leaked parent route would 404 the inner
// request instead of matching its own path.
func WithoutChiRouteContext(ctx context.Context) context.Context {
	return withoutChiRouteContext(ctx)
}
