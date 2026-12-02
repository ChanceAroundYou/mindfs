package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodes"

	"github.com/go-chi/chi/v5"
)

func relayNameTestHandler(t *testing.T) (*HTTPHandler, *controlsync.Store, *nodes.Store) {
	t.Helper()
	cs, err := controlsync.Open(filepath.Join(t.TempDir(), "control_sync.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	if err := cs.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	nodeStore, err := nodes.NewStoreAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &HTTPHandler{
		AppContext:       &AppContext{Nodes: nodeStore},
		ControlSyncRelay: &testRelayService{store: cs},
	}
	return h, cs, nodeStore
}

func postRelayName(t *testing.T, h *HTTPHandler, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	router := chi.NewRouter()
	router.Post("/api/nodes/{id}/relay-name", h.handleNodeRelayName)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/nodes/"+id+"/relay-name", strings.NewReader(body)))
	return rec
}

func TestNodeRelayNameRename(t *testing.T) {
	h, cs, nodeStore := relayNameTestHandler(t)
	ctx := context.Background()
	if _, err := cs.ObserveEdge(ctx, "pc", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := cs.SetRelayName(ctx, "pc", "edge-pc"); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeStore.Upsert(nodes.NodeConnection{
		ID: "pc-wsl", Name: "pc-wsl", URL: "https://pc.example",
		InstanceID: "pc", Role: "worker", RelayURL: "https://home.example/mindfs/relay/edge-pc",
	}); err != nil {
		t.Fatal(err)
	}

	rec := postRelayName(t, h, "pc-wsl", `{"name":"pc-office"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"pc-office"`) {
		t.Fatalf("status = %d body %s", rec.Code, rec.Body.String())
	}
	edge, err := cs.EdgeByRelayName(ctx, "pc-office")
	if err != nil || edge.InstanceID != "pc" {
		t.Fatalf("新名字未生效：edge=%+v err=%v", edge, err)
	}
}

func TestNodeRelayNameRejections(t *testing.T) {
	h, cs, nodeStore := relayNameTestHandler(t)
	ctx := context.Background()
	if _, err := cs.ObserveEdge(ctx, "pc", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.ObserveEdge(ctx, "other", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := cs.SetRelayName(ctx, "other", "taken-name"); err != nil {
		t.Fatal(err)
	}
	for _, row := range []nodes.NodeConnection{
		{ID: "pc-wsl", Name: "pc-wsl", URL: "https://pc.example", InstanceID: "pc", Role: "worker"},
		{ID: "fn", Name: "fn", URL: "https://fn.example", Role: "worker"},
		{ID: "ghost", Name: "ghost", URL: "https://ghost.example", InstanceID: "ghost", Role: "worker"},
	} {
		if _, err := nodeStore.Upsert(row); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		name string
		id   string
		body string
		want int
	}{
		{"非法名字", "pc-wsl", `{"name":"Bad Name"}`, http.StatusBadRequest},
		{"名字被占用", "pc-wsl", `{"name":"taken-name"}`, http.StatusConflict},
		{"没有设备身份", "fn", `{"name":"fn-office"}`, http.StatusBadRequest},
		{"未登记 relay", "ghost", `{"name":"ghost-office"}`, http.StatusConflict},
		{"坏请求体", "pc-wsl", `{`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		rec := postRelayName(t, h, tc.id, tc.body)
		if rec.Code != tc.want {
			t.Fatalf("%s: status = %d, want %d, body %s", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}
}
