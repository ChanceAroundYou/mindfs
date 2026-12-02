package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodes"

	"github.com/go-chi/chi/v5"
)

func roleSwitchTestHandler(t *testing.T) (*HTTPHandler, *testRelayService, *nodes.Store) {
	t.Helper()
	nodeStore, err := nodes.NewStoreAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := &testRelayService{hub: controlsync.NewRelayHub()}
	h := &HTTPHandler{
		AppContext:       &AppContext{Nodes: nodeStore},
		ControlSyncRelay: svc,
	}
	return h, svc, nodeStore
}

func postNodeRole(t *testing.T, h *HTTPHandler, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	router := chi.NewRouter()
	router.Post("/api/nodes/{id}/role", h.handleNodeRoleSwitch)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/nodes/"+id+"/role", strings.NewReader(body)))
	return rec
}

func TestNodeRoleSwitchDeliversCommand(t *testing.T) {
	h, svc, store := roleSwitchTestHandler(t)
	if _, err := store.Upsert(nodes.NodeConnection{ID: "pc-wsl", Name: "pc-wsl", URL: "https://pc.example", InstanceID: "pc", Role: "worker"}); err != nil {
		t.Fatal(err)
	}
	var got controlsync.Command
	svc.sendCommand = func(_ context.Context, instanceID string, cmd controlsync.Command) (controlsync.CommandResult, error) {
		if instanceID != "pc" {
			t.Fatalf("instanceID = %q", instanceID)
		}
		got = cmd
		return controlsync.CommandResult{ID: cmd.ID, OK: true, Restarting: true}, nil
	}

	rec := postNodeRole(t, h, "pc-wsl", `{"role":"edge","force":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", rec.Code, rec.Body.String())
	}
	if got.Kind != controlsync.CommandSwitchRole || got.Role != "edge" || !got.Force {
		t.Fatalf("指令 = %+v", got)
	}
	if !strings.Contains(rec.Body.String(), `"restarting":true`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestNodeRoleSwitchTimeoutIsAccepted(t *testing.T) {
	h, svc, store := roleSwitchTestHandler(t)
	if _, err := store.Upsert(nodes.NodeConnection{ID: "pc-wsl", Name: "pc-wsl", URL: "https://pc.example", InstanceID: "pc", Role: "worker"}); err != nil {
		t.Fatal(err)
	}
	svc.sendCommand = func(context.Context, string, controlsync.Command) (controlsync.CommandResult, error) {
		return controlsync.CommandResult{}, controlsync.ErrCommandTimeout
	}
	rec := postNodeRole(t, h, "pc-wsl", `{"role":"edge"}`)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"pending":true`) {
		t.Fatalf("status = %d body %s", rec.Code, rec.Body.String())
	}
}

func TestNodeRoleSwitchRejections(t *testing.T) {
	h, svc, store := roleSwitchTestHandler(t)
	h.NodeID = "home"
	for _, row := range []nodes.NodeConnection{
		{ID: "home", Name: "home", URL: "https://home.example", Role: "controller"},
		{ID: "fn", Name: "fn", URL: "https://fn.example", Role: "worker"},
		{ID: "offline", Name: "offline", URL: "https://offline.example", InstanceID: "edgebox", Role: "edge"},
		{ID: "ctrl2", Name: "ctrl2", URL: "https://ctrl2.example", InstanceID: "ctrl2", Role: "control"},
	} {
		if _, err := store.Upsert(row); err != nil {
			t.Fatal(err)
		}
	}
	svc.sendCommand = func(context.Context, string, controlsync.Command) (controlsync.CommandResult, error) {
		return controlsync.CommandResult{}, controlsync.ErrRelayOffline
	}

	cases := []struct {
		name string
		id   string
		body string
		want int
	}{
		{"切主控走接管", "fn", `{"role":"controller"}`, http.StatusConflict},
		{"未知角色", "fn", `{"role":"boss"}`, http.StatusBadRequest},
		{"缺少角色", "fn", `{}`, http.StatusBadRequest},
		{"本机走本地身份区", "home", `{"role":"worker"}`, http.StatusConflict},
		{"没有设备身份", "fn", `{"role":"edge"}`, http.StatusConflict},
		{"节点不在线", "offline", `{"role":"worker"}`, http.StatusConflict},
		{"主控走交接降级", "ctrl2", `{"role":"worker"}`, http.StatusConflict},
		{"节点不存在", "ghost", `{"role":"worker"}`, http.StatusNotFound},
	}
	for _, tc := range cases {
		rec := postNodeRole(t, h, tc.id, tc.body)
		if rec.Code != tc.want {
			t.Fatalf("%s: status = %d, want %d, body %s", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}
}

// 目标节点回执失败时，把原因原样带回给 UI（例如目标没有对应角色的配置档）。
func TestNodeRoleSwitchAckError(t *testing.T) {
	h, svc, store := roleSwitchTestHandler(t)
	if _, err := store.Upsert(nodes.NodeConnection{ID: "pc-wsl", Name: "pc-wsl", URL: "https://pc.example", InstanceID: "pc", Role: "worker"}); err != nil {
		t.Fatal(err)
	}
	svc.sendCommand = func(_ context.Context, _ string, cmd controlsync.Command) (controlsync.CommandResult, error) {
		return controlsync.CommandResult{ID: cmd.ID, Error: "no valid profile configured for role edge"}, nil
	}
	rec := postNodeRole(t, h, "pc-wsl", `{"role":"edge"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "no valid profile") {
		t.Fatalf("status = %d body %s", rec.Code, rec.Body.String())
	}
}
