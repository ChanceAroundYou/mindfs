package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/nodes"
)

type nodeAdminTokens struct{ calls int }

func (s *nodeAdminTokens) IssueRelayToken(_ context.Context, id, role, name string, _ time.Duration) (controlsync.RelayTokenIssued, error) {
	s.calls++
	return controlsync.RelayTokenIssued{Token: "test-secret", RelayToken: controlsync.RelayToken{InstanceID: id, Role: role, Name: name}}, nil
}
func (*nodeAdminTokens) ListRelayTokens(context.Context) ([]controlsync.RelayToken, error) {
	return nil, nil
}
func (*nodeAdminTokens) RevokeRelayToken(context.Context, string) (bool, error) { return false, nil }

func TestLocalNodeAdminRegistrationAndEnrollment(t *testing.T) {
	store, err := nodes.NewStoreAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tokens := &nodeAdminTokens{}
	hub := controlsync.NewRelayHub()
	h := &HTTPHandler{AppContext: &AppContext{Nodes: store}, NodeRole: nodeinfo.RoleController, LocalListenAddr: "127.0.0.1:7433", EnrollmentTokens: tokens, ControlSyncRelay: &testRelayService{hub: hub}}
	router := chi.NewRouter()
	h.registerLocalRoutes(router)
	call := func(path, body, remote string) *httptest.ResponseRecorder {
		t.Helper()
		r := agentRequest(http.MethodPost, path)
		r.RemoteAddr = remote
		r.Body = io.NopCloser(strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(localHeaderName, localHeaderValue)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	path := "/local/api/agent/nodes/register"
	invalid := call(path, `{"name":"bad/name","role":"worker","relay_url":"https://example.test/relay/bad"}`, "127.0.0.1:50000")
	if invalid.Code != 400 {
		t.Fatalf("invalid name: %d", invalid.Code)
	}
	body := `{"name":"hasee-wsl","role":"worker","relay_url":"https://example.test/relay/hasee-wsl"}`
	rec := call(path, body, "127.0.0.1:50000")
	if rec.Code != 201 {
		t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}
	var node nodes.NodeConnection
	if json.Unmarshal(rec.Body.Bytes(), &node) != nil || node.ID == "" || node.InstanceID != node.ID {
		t.Fatalf("bad node %s", rec.Body.String())
	}
	if rec = call(path, body, "127.0.0.1:50000"); rec.Code != 409 {
		t.Fatalf("duplicate: %d %s", rec.Code, rec.Body.String())
	}
	online := call("/local/api/agent/nodes/online?name=hasee-wsl", "", "127.0.0.1:50000")
	// The helper uses POST, while online must be a GET.
	if online.Code != 405 {
		t.Fatalf("online method: %d", online.Code)
	}

	getOnline := func() *httptest.ResponseRecorder {
		r := agentRequest(http.MethodGet, "/local/api/agent/nodes/online?name=hasee-wsl")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	if rec := getOnline(); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"online":false`) {
		t.Fatalf("offline: %d %s", rec.Code, rec.Body.String())
	}
	edge, err := hub.Register(node.ID, node.Name, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Unregister(edge)
	if rec := getOnline(); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"online":true`) {
		t.Fatalf("online: %d %s", rec.Code, rec.Body.String())
	}
	tokenPath := "/local/api/agent/nodes/issue-token"
	rec = call(tokenPath, `{"name":"hasee-wsl","ttl_hours":720}`, "127.0.0.1:50000")
	if rec.Code != 201 || !strings.Contains(rec.Body.String(), "test-secret") || tokens.calls != 1 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("issue: %d %s", rec.Code, rec.Body.String())
	}
	rec = call(tokenPath, `{"name":"hasee-wsl"}`, "192.0.2.2:50000")
	if rec.Code != 403 || tokens.calls != 1 {
		t.Fatalf("remote: %d", rec.Code)
	}

	for _, tc := range []struct{ name, host, origin string }{
		{"host", "malicious.example:7433", ""},
		{"origin", "127.0.0.1:7433", "https://malicious.example"},
	} {
		r := agentRequest(http.MethodPost, tokenPath)
		r.Host = tc.host
		r.Header.Set(localHeaderName, localHeaderValue)
		r.Header.Set("Content-Type", "application/json")
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		r.Body = io.NopCloser(strings.NewReader(`{"name":"hasee-wsl"}`))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != 403 || tokens.calls != 1 {
			t.Fatalf("%s: %d calls=%d", tc.name, w.Code, tokens.calls)
		}
	}
	h.NodeRole = nodeinfo.RoleWorker
	rec = call(tokenPath, `{"name":"hasee-wsl"}`, "127.0.0.1:50000")
	if rec.Code != 403 || tokens.calls != 1 {
		t.Fatalf("worker: %d", rec.Code)
	}
}

func TestLocalNodeSetURLPreservesNodeAndRejectsInvalid(t *testing.T) {
	store, err := nodes.NewStoreAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	original := nodes.NodeConnection{ID: "id1", Name: "pc", Role: "edge", InstanceID: "pc", RelayURL: "https://relay.example/pc", URL: "https://old.example/mindfs", Color: "#abcd12", Order: 3, Remote: true}
	if _, err = store.Upsert(original); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Upsert(nodes.NodeConnection{ID: "id2", Name: "wsl", Role: "worker", URL: "https://host.example/mindfs-wsl"}); err != nil {
		t.Fatal(err)
	}
	h := &HTTPHandler{AppContext: &AppContext{Nodes: store}, NodeRole: nodeinfo.RoleController, LocalListenAddr: "127.0.0.1:7433"}
	router := chi.NewRouter()
	h.registerLocalRoutes(router)
	call := func(body, remote string) *httptest.ResponseRecorder {
		r := agentRequest(http.MethodPost, "/local/api/agent/nodes/set-url")
		r.RemoteAddr = remote
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(localHeaderName, localHeaderValue)
		r.Body = io.NopCloser(strings.NewReader(body))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	for _, body := range []string{`{"name":"pc","url":"javascript:bad"}`, `{"name":"pc","url":"https://host.example/mindfs-wsl"}`, `{"name":"missing","url":"https://host.example/mindfs"}`} {
		if w := call(body, "127.0.0.1:50000"); w.Code != 400 {
			t.Fatalf("invalid %s: %d %s", body, w.Code, w.Body.String())
		}
	}
	if w := call(`{"name":"pc","url":"https://host.example/mindfs"}`, "192.0.2.2:1234"); w.Code != 403 {
		t.Fatalf("remote %d", w.Code)
	}
	w := call(`{"name":"pc","url":"https://host.example/mindfs/"}`, "127.0.0.1:50000")
	if w.Code != 200 {
		t.Fatalf("update %d %s", w.Code, w.Body.String())
	}
	var got nodes.NodeConnection
	if err = json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	original.URL = "https://host.example/mindfs"
	if got != original {
		t.Fatalf("fields changed: got %+v want %+v", got, original)
	}
	h.NodeRole = nodeinfo.RoleWorker
	if w = call(`{"name":"pc","url":"https://other.example"}`, "127.0.0.1:50000"); w.Code != 403 {
		t.Fatalf("worker %d", w.Code)
	}
}
