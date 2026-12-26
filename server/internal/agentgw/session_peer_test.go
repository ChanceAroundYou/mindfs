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
