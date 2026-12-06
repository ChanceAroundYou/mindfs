package agentgw

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"mindfs/server/internal/controlsync"
)

func testRouter(t *testing.T, cfg RouterConfig) *Router {
	t.Helper()
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 2 * time.Second}
	}
	r, err := NewRouter(cfg)
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	return r
}

func TestRouterRemoteNodeFallsBackToRelay(t *testing.T) {
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("via-relay:" + r.URL.Path))
	}))
	defer relay.Close()

	router := testRouter(t, RouterConfig{
		PrimaryURL: "http://controller.invalid",
		Nodes: func() []Node {
			// 127.0.0.1:1 refuses connections, so the direct attempt fails.
			return []Node{{Name: "pc-wsl", URL: "http://127.0.0.1:1", RelayURL: relay.URL}}
		},
	})

	resp, err := router.DoNode(context.Background(), "u1", "pc-wsl", http.MethodGet, "/api/ping", nil)
	if err != nil {
		t.Fatalf("DoNode: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got := string(resp.Body); got != "via-relay:/api/ping" {
		t.Fatalf("body = %q, want relay response", got)
	}
}

func TestRouterRemoteNodeRelayOnly(t *testing.T) {
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("relay-only:" + r.URL.Path))
	}))
	defer relay.Close()

	router := testRouter(t, RouterConfig{
		PrimaryURL: "http://controller.invalid",
		Nodes: func() []Node {
			return []Node{{Name: "fn", RelayURL: relay.URL}}
		},
	})

	resp, err := router.DoNode(context.Background(), "u1", "fn", http.MethodGet, "/api/ping", nil)
	if err != nil {
		t.Fatalf("DoNode: %v", err)
	}
	if resp.StatusCode != http.StatusOK || string(resp.Body) != "relay-only:/api/ping" {
		t.Fatalf("relay-only response = %d %q", resp.StatusCode, resp.Body)
	}
}

func TestRouterEdgeOfflineControlPlaneDegradesAndRelay503(t *testing.T) {
	router := testRouter(t, RouterConfig{
		PrimaryURL: "http://controller.invalid",
		Edge:       true,
		Mode:       func() controlsync.Mode { return controlsync.ModeOfflineLocal },
		LocalControlPlane: func(_ context.Context, _ string, _ string, path string, _ []byte) (Response, error) {
			return Response{StatusCode: http.StatusOK, Body: []byte("local-replica:" + path)}, nil
		},
		Nodes: func() []Node {
			return []Node{{Name: "pc-wsl", RelayURL: "http://127.0.0.1:1"}}
		},
	})

	resp, err := router.DoControlPlane(context.Background(), "u1", http.MethodGet, "/api/users", nil)
	if err != nil {
		t.Fatalf("DoControlPlane: %v", err)
	}
	if resp.StatusCode != http.StatusOK || string(resp.Body) != "local-replica:/api/users" {
		t.Fatalf("offline control plane = %d %q, want local replica", resp.StatusCode, resp.Body)
	}

	resp, err = router.DoNode(context.Background(), "u1", "pc-wsl", http.MethodGet, "/api/thing", nil)
	if err != nil {
		t.Fatalf("DoNode offline edge: %v", err)
	}
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("offline edge relay status = %d, want 503", resp.StatusCode)
	}
}

func TestRouterEdgeOnlineForwardsControlPlane(t *testing.T) {
	controller := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("user") != "u1" {
			t.Errorf("user param = %q, want u1", r.URL.Query().Get("user"))
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("forwarded:" + r.URL.Path))
	}))
	defer controller.Close()

	router := testRouter(t, RouterConfig{
		PrimaryURL: controller.URL,
		Edge:       true,
		Mode:       func() controlsync.Mode { return controlsync.ModeOnline },
	})
	resp, err := router.DoControlPlane(context.Background(), "u1", http.MethodGet, "/api/users", nil)
	if err != nil {
		t.Fatalf("DoControlPlane: %v", err)
	}
	if string(resp.Body) != "forwarded:/api/users" {
		t.Fatalf("body = %q, want forwarded controller response", resp.Body)
	}
}
