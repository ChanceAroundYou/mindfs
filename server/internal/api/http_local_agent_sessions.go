package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/go-chi/chi/v5"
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

	if targetNode == "" || targetNode == strings.TrimSpace(h.NodeName) {
		h.serveLocalAgentSessionLocal(w, r, suffix)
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
	path := "/api/sessions" + suffix
	if raw := r.URL.RawQuery; raw != "" {
		path += "?" + stripNodeQuery(raw)
	}
	resp, err := h.AgentRouter.DoNode(r.Context(), identity.UserID, targetNode, r.Method, path, body)
	h.writeAgentResponse(w, resp, err)
}

// serveLocalAgentSessionLocal replays the request through the in-process router
// so local and remote dispatches share one code path (the real /api handlers).
func (h *HTTPHandler) serveLocalAgentSessionLocal(w http.ResponseWriter, r *http.Request, suffix string) {
	body, err := readLocalAgentBody(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	path := "/api/sessions" + suffix
	if raw := r.URL.RawQuery; raw != "" {
		path += "?" + stripNodeQuery(raw)
	}
	req := httptest.NewRequest(r.Method, path, bytes.NewReader(body))
	req = req.WithContext(withoutChiRouteContext(r.Context()))
	req.RemoteAddr = r.RemoteAddr
	req.Host = r.Host
	for key, values := range r.Header {
		if strings.EqualFold(key, localCLIHeaderName) || strings.EqualFold(key, callerTokenHeaderName) {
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
func localAgentSessionSuffix(r *http.Request) string {
	const marker = "/local/api/agent/sessions"
	rest := strings.TrimPrefix(r.URL.Path, marker)
	rest = strings.TrimSpace(rest)
	if rest == "" || rest == "/" {
		return ""
	}
	return "/" + strings.TrimPrefix(rest, "/")
}

func readLocalAgentBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	return io.ReadAll(io.LimitReader(r.Body, localMaxBody))
}

// routeCtxStrip forwards ctx except chi's RouteCtxKey. Replaying through
// h.Routes() from inside a live chi request would otherwise hand the inner mux
// the outer routing context; chi treats any pre-existing RouteCtxKey as "already
// routed by a parent", skips fresh matching, and reuses the stale outer path.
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

// stripNodeQuery removes the gateway-only `node` query parameter before the
// request is forwarded to a data-plane /api/sessions path.
func stripNodeQuery(raw string) string {
	parts := strings.Split(raw, "&")
	out := parts[:0]
	for _, part := range parts {
		if strings.HasPrefix(part, "node=") {
			continue
		}
		if part != "" {
			out = append(out, part)
		}
	}
	return strings.Join(out, "&")
}
