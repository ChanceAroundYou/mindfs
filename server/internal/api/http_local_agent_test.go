package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"mindfs/server/internal/auth"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
)

func newAgentGatewayTestHandler(reg *agentgw.CallerRegistry) *HTTPHandler {
	return &HTTPHandler{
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

func TestLocalAgentGatewayRequiresLoopback(t *testing.T) {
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

	// G-ZK batch 6: no local CLI token is required; loopback guard + caller
	// identity suffice. A valid caller token on a loopback GET returns identity.
	req := agentRequest(http.MethodGet, "/local/api/agent/whoami")
	req.Header.Set("X-MindFS-Caller-Token", callerToken)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("missing local CLI token status = %d, want 200 (token removed)", rec.Code)
	}

	// A stale caller token is 401 caller_token_expired, not headless.
	req = agentRequest(http.MethodGet, "/local/api/agent/whoami")
	req.Header.Set("X-MindFS-Caller-Token", "stale-token")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "caller_token_expired") {
		t.Fatalf("stale caller token = %d %q, want 401 caller_token_expired", rec.Code, rec.Body.String())
	}

	// A valid pair returns the exact identity.
	req = agentRequest(http.MethodGet, "/local/api/agent/whoami")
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

	if got := get(false); got.Role != agentgw.RoleLocalCLI || got.NodeName != "home" {
		t.Fatalf("headless identity = %+v", got)
	}
	if got := get(true); got.Role != agentgw.RoleLocalCLI {
		t.Fatalf("TTY must not elevate identity: %+v", got)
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

func gatewayOperatorStore(t *testing.T) (*auth.Store, string) {
	t.Helper()
	dir := t.TempDir()
	password := rand.Text()
	if err := os.WriteFile(filepath.Join(dir, "login.json"), []byte(`{"password":"`+password+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := auth.EnsureStoreAt(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	return store, password
}
func TestGatewayVerifiedOperator(t *testing.T) {
	store, password := gatewayOperatorStore(t)
	reg := agentgw.NewCallerRegistry()
	h := newAgentGatewayTestHandler(reg)
	h.AppContext = &AppContext{Auth: store}
	worker := reg.Issue(agentgw.CallerIdentity{Role: agentgw.RoleWorker, UserID: store.PrimaryUserID()})
	for _, tc := range []struct {
		name, token, password string
		allow                 bool
	}{{"verified", "", password, true}, {"invalid", "", rand.Text(), false}, {"mixed", worker, password, false}, {"expired", rand.Text(), password, false}} {
		t.Run(tc.name, func(t *testing.T) {
			req := agentRequest(http.MethodGet, "/local/api/agent/whoami")
			req.SetBasicAuth("admin", tc.password)
			if tc.token != "" {
				req.Header.Set(callerTokenHeaderName, tc.token)
			}
			rec := httptest.NewRecorder()
			id, ok := h.localAgentCaller(rec, req)
			if ok != tc.allow || (!ok && rec.Code != http.StatusUnauthorized) || (ok && (id.Role != agentgw.RoleOperator || id.UserID != store.PrimaryUserID())) {
				t.Fatalf("status=%d role=%s", rec.Code, id.Role)
			}
			if req.Header.Get("Authorization") != "" {
				t.Fatal("credentials left for forwarding")
			}
		})
	}
}
