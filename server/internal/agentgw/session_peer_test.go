package agentgw

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSessionPeer(t *testing.T) {
	var paths []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	nodes := []Node{{ID: "a", Name: "fn", Role: "worker", RelayURL: "https://ignored.invalid/relay/fn"}, {ID: "home", Name: "home", Role: "controller", URL: "https://ignored.invalid"}}
	router, err := NewRouter(RouterConfig{Nodes: func() []Node { return nodes }, PrimaryURL: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"fn", "a", "home"} {
		peer, ok := router.SessionPeer(context.Background(), target)
		if !ok {
			t.Fatal(target)
		}
		resp, err := router.PostSessionLink(t.Context(), peer, "user", "/api/sessions/key/messages", nil, nil)
		if err != nil || resp.StatusCode != 202 {
			t.Fatalf("%s: %v %d", target, err, resp.StatusCode)
		}
	}
	if len(paths) != 3 || paths[0] != "/relay/fn/api/sessions/key/messages?user=user" || paths[1] != paths[0] || paths[2] != "/api/sessions/key/messages?user=user" {
		t.Fatal(paths)
	}
	nodes = append(nodes, Node{ID: "b", Name: "fn"})
	for _, target := range []string{"fn", "unknown", ""} {
		if _, ok := router.SessionPeer(t.Context(), target); ok {
			t.Fatalf("ambiguous or missing peer %q", target)
		}
	}
}

func TestProjectPeerBridgeTransportsUseFixedRoutes(t *testing.T) {
	var got []string
	primary := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.RequestURI())
		if r.Header.Get("X-Test") != "forward" {
			t.Errorf("forward header = %q", r.Header.Get("X-Test"))
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer primary.Close()
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.RequestURI())
		if r.Header.Get("X-Test") != "source" {
			t.Errorf("source header = %q", r.Header.Get("X-Test"))
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer local.Close()
	router, err := NewRouter(RouterConfig{PrimaryURL: primary.URL, LocalBaseURL: local.URL, HTTPClient: primary.Client()})
	if err != nil {
		t.Fatal(err)
	}
	peer := Node{Name: "worker", Role: "worker"}
	resp, err := router.PostProjectSourceCheck(t.Context(), peer, "acct", []byte(`{"check":true}`), map[string]string{"X-Test": "source"})
	if err != nil || resp.StatusCode != http.StatusAccepted {
		t.Fatalf("source check: status=%d err=%v", resp.StatusCode, err)
	}
	resp, err = router.PostProjectViaController(t.Context(), "acct", []byte(`{"forward":true}`), map[string]string{"X-Test": "forward"})
	if err != nil || resp.StatusCode != http.StatusAccepted {
		t.Fatalf("controller forward: status=%d err=%v", resp.StatusCode, err)
	}
	want := []string{"/relay/worker/api/project-command/source-check?user=acct", "/api/project-command/forward?user=acct"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("routes = %#v, want %#v", got, want)
	}
	peer.Role = "edge"
	if _, err := router.PostProjectSourceCheck(t.Context(), peer, "acct", nil, map[string]string{"X-Test": "source"}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Node{{Name: "bad/name", Role: "worker"}, {Name: "worker", Role: "controller"}, {Name: "unknown", Role: "unknown"}} {
		if _, err := router.PostProjectSourceCheck(t.Context(), bad, "acct", nil, nil); err == nil {
			t.Fatalf("accepted invalid peer: %+v", bad)
		}
	}
}
