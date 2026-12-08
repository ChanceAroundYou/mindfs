package agentgw

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"mindfs/server/internal/controlsync"
)

// TestRouterResolvesLocalNodeByIdentity 钉住审批执行器的自目标解析：审批卡里
// 存的是本机身份（主控首页是「主控」，worker 是主机名），而节点表里主控行可能
// 叫「home」。DoNode 必须先认本机 ID/显示名，再查节点表，否则本机审批永远
// unknown node，跨节点能力反而把本机动作挡死。
func TestRouterResolvesLocalNodeByIdentity(t *testing.T) {
	var got string
	router := testRouter(t, RouterConfig{
		PrimaryURL:    "http://controller.invalid",
		LocalNodeID:   "home",
		LocalNodeName: "主控",
		LocalControlPlane: func(_ context.Context, userID, method, path string, _ []byte) (Response, error) {
			got = userID + " " + method + " " + path
			return Response{StatusCode: http.StatusOK, Body: []byte("local")}, nil
		},
		Nodes: func() []Node { return []Node{{ID: "home", Name: "home"}} },
	})
	for _, target := range []string{"home", "主控"} {
		got = ""
		resp, err := router.DoNode(context.Background(), "u1", target, http.MethodPost, "/api/tasks/t1/cancel", []byte(`{}`))
		if err != nil {
			t.Fatalf("DoNode(%q): %v", target, err)
		}
		if resp.StatusCode != http.StatusOK || string(resp.Body) != "local" {
			t.Fatalf("DoNode(%q) = %d %q, want via local control plane", target, resp.StatusCode, resp.Body)
		}
		if got != "u1 POST /api/tasks/t1/cancel" {
			t.Fatalf("local dispatch target %q got %q", target, got)
		}
	}
}

// TestRouterResolvesLocalNodeViaLoopback 钉住 worker 的自目标解析：worker 没有
// LocalControlPlane，只能靠本机回环地址自调；节点表里没有本机显示名也要能通。
func TestRouterResolvesLocalNodeViaLoopback(t *testing.T) {
	var seen string
	loop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Method + " " + r.URL.Path + "?user=" + r.URL.Query().Get("user")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("loopback"))
	}))
	defer loop.Close()

	router := testRouter(t, RouterConfig{
		PrimaryURL:    "http://controller.invalid",
		LocalNodeID:   "721372d9",
		LocalNodeName: "localhost",
		LocalBaseURL:  loop.URL,
		Nodes:         func() []Node { return []Node{{ID: "home", Name: "home"}} },
	})
	resp, err := router.DoNode(context.Background(), "u1", "localhost", http.MethodPost, "/api/tasks/t1/cancel", []byte(`{}`))
	if err != nil {
		t.Fatalf("DoNode: %v", err)
	}
	if resp.StatusCode != http.StatusOK || string(resp.Body) != "loopback" {
		t.Fatalf("DoNode = %d %q, want loopback", resp.StatusCode, resp.Body)
	}
	if seen != "POST /api/tasks/t1/cancel?user=u1" {
		t.Fatalf("loopback saw %q", seen)
	}
}

// TestRouterLocalTargetIgnoresEdgeOffline 钉住 edge 离线的自目标：本机动作不
// 依赖 relay，离线时也不能被 503 挡掉。
func TestRouterLocalTargetIgnoresEdgeOffline(t *testing.T) {
	router := testRouter(t, RouterConfig{
		PrimaryURL:    "http://controller.invalid",
		Edge:          true,
		Mode:          func() controlsync.Mode { return controlsync.ModeOfflineLocal },
		LocalNodeID:   "pc",
		LocalNodeName: "pc",
		LocalControlPlane: func(_ context.Context, _, _, _ string, _ []byte) (Response, error) {
			return Response{StatusCode: http.StatusOK, Body: []byte("local")}, nil
		},
	})
	resp, err := router.DoNode(context.Background(), "u1", "pc", http.MethodPost, "/api/tasks/t1/cancel", nil)
	if err != nil {
		t.Fatalf("DoNode: %v", err)
	}
	if resp.StatusCode != http.StatusOK || string(resp.Body) != "local" {
		t.Fatalf("DoNode = %d %q, want local dispatch", resp.StatusCode, resp.Body)
	}
}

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

func TestRouterLocalControllerUsesLocalControlPlane(t *testing.T) {
	called := false
	router := testRouter(t, RouterConfig{
		PrimaryURL: "http://controller.invalid",
		Edge:       false,
		LocalControlPlane: func(_ context.Context, userID, method, path string, _ []byte) (Response, error) {
			called = true
			return Response{StatusCode: http.StatusOK, Body: []byte("local:" + userID + ":" + method + ":" + path)}, nil
		},
		Nodes: func() []Node { return nil },
	})
	resp, err := router.DoControlPlane(context.Background(), "u1", http.MethodGet, "/api/nodes", nil)
	if err != nil {
		t.Fatalf("DoControlPlane: %v", err)
	}
	if !called {
		t.Fatal("expected controller DoControlPlane to call LocalControlPlane directly")
	}
	if resp.StatusCode != http.StatusOK || string(resp.Body) != "local:u1:GET:/api/nodes" {
		t.Fatalf("resp = %d %q", resp.StatusCode, resp.Body)
	}
}

func TestRouterLookupNodeRefreshesCacheOnMiss(t *testing.T) {
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("reached-after-refresh"))
	}))
	defer relay.Close()

	calls := 0
	controller := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/nodes" {
			http.NotFound(w, r)
			return
		}
		calls++
		w.Header().Set("Content-Type", "application/json")
		if calls == 1 {
			_, _ = w.Write([]byte(`[{"id":"home","name":"home","role":"controller"}]`))
			return
		}
		_, _ = w.Write([]byte(`[{"id":"home","name":"home","role":"controller"},{"id":"n2","name":"pc-wsl","relayUrl":"` + relay.URL + `","role":"worker"}]`))
	}))
	defer controller.Close()

	router := testRouter(t, RouterConfig{
		PrimaryURL: controller.URL,
		NodesTTL:   time.Hour,
	})
	// Prime the cache with only "home".
	if _, err := router.DoNode(context.Background(), "u1", "missing", http.MethodGet, "/api/ping", nil); err == nil {
		t.Fatal("expected error for unknown node")
	}
	// Second lookup for newly added "pc-wsl" within NodesTTL must refresh on miss.
	resp, err := router.DoNode(context.Background(), "u1", "pc-wsl", http.MethodGet, "/api/ping", nil)
	if err != nil {
		t.Fatalf("DoNode after cache miss refresh: %v", err)
	}
	if string(resp.Body) != "reached-after-refresh" {
		t.Fatalf("body = %q, want reached-after-refresh", resp.Body)
	}
}
