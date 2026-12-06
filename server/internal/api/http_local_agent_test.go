package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
)

func newAgentGatewayTestHandler(reg *agentgw.CallerRegistry) *HTTPHandler {
	return &HTTPHandler{
		LocalCLIToken:   "local-cli-secret",
		LocalListenAddr: "127.0.0.1:7433",
		NodeName:        "home",
		CallerRegistry:  reg,
	}
}

func agentRequest(method, target string) *http.Request {
	req := httptest.NewRequest(method, target, nil)
	req.RemoteAddr = "127.0.0.1:50000"
	req.Host = "127.0.0.1:7433"
	return req
}

func TestLocalAgentGatewayRequiresLoopbackAndCLIToken(t *testing.T) {
	reg := agentgw.NewCallerRegistry()
	h := newAgentGatewayTestHandler(reg)
	r := chi.NewRouter()
	h.registerLocalRoutes(r)

	identity := agentgw.CallerIdentity{
		UserID:     "u1",
		NodeName:   "home",
		RootID:     "mindfs",
		SessionKey: "sess-a",
		TaskID:     "task_1",
		Role:       agentgw.RoleWorker,
	}
	callerToken := reg.Issue(identity)

	// Missing the loopback CLI token on a GET is a 403.
	req := agentRequest(http.MethodGet, "/local/api/agent/whoami")
	req.Header.Set("X-MindFS-Caller-Token", callerToken)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing local CLI token status = %d, want 403", rec.Code)
	}

	// A stale caller token is 401 caller_token_expired, not headless.
	req = agentRequest(http.MethodGet, "/local/api/agent/whoami")
	req.Header.Set(localCLIHeaderName, "local-cli-secret")
	req.Header.Set("X-MindFS-Caller-Token", "stale-token")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "caller_token_expired") {
		t.Fatalf("stale caller token = %d %q, want 401 caller_token_expired", rec.Code, rec.Body.String())
	}

	// A valid pair returns the exact identity.
	req = agentRequest(http.MethodGet, "/local/api/agent/whoami")
	req.Header.Set(localCLIHeaderName, "local-cli-secret")
	req.Header.Set("X-MindFS-Caller-Token", callerToken)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("whoami status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var got agentgw.CallerIdentity
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode whoami: %v", err)
	}
	if got != identity {
		t.Fatalf("whoami identity = %+v, want %+v", got, identity)
	}
}

func TestLocalAgentGatewayHeadlessRole(t *testing.T) {
	h := newAgentGatewayTestHandler(agentgw.NewCallerRegistry())
	r := chi.NewRouter()
	h.registerLocalRoutes(r)

	get := func(tty bool) agentgw.CallerIdentity {
		req := agentRequest(http.MethodGet, "/local/api/agent/whoami")
		req.Header.Set(localCLIHeaderName, "local-cli-secret")
		if tty {
			req.Header.Set("X-MindFS-CLI-TTY", "1")
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("whoami status = %d: %s", rec.Code, rec.Body.String())
		}
		var got agentgw.CallerIdentity
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode whoami: %v", err)
		}
		return got
	}

	if got := get(false); got.Role != agentgw.RoleHeadless || got.NodeName != "home" {
		t.Fatalf("headless identity = %+v", got)
	}
	if got := get(true); got.Role != agentgw.RoleOperatorTTY {
		t.Fatalf("operator tty identity = %+v", got)
	}
}

type fakeRelayHub struct{}

func (fakeRelayHub) EdgeByRelayName(context.Context, string) (controlsync.EdgeInfo, error) {
	panic("relay hub must not be consulted for local management paths")
}

func (fakeRelayHub) Acquire(context.Context, string) (net.Conn, error) { panic("unused") }
func (fakeRelayHub) Online(string) bool                                { return false }

func TestLocalAgentGatewayBlockedOverRelay(t *testing.T) {
	handler := NewRelayHandler(fakeRelayHub{})
	req := httptest.NewRequest(http.MethodGet, "/relay/edge1/local/api/agent/whoami", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("relay local path status = %d, want 404", rec.Code)
	}
}
