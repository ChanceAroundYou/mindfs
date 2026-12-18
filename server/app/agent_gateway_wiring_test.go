package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/nodes"

	_ "modernc.org/sqlite"
)

func TestLocalLoopbackBaseURL(t *testing.T) {
	cases := []struct {
		name   string
		addr   string
		prefix string
		useTLS bool
		want   string
	}{
		{"loopback with prefix", "127.0.0.1:7331", "/mindfs", false, "http://127.0.0.1:7331/mindfs"},
		{"wildcard v4 normalized", "0.0.0.0:7331", "/mindfs", false, "http://127.0.0.1:7331/mindfs"},
		{"wildcard v6 normalized", "[::]:7331", "/mindfs", false, "http://127.0.0.1:7331/mindfs"},
		{"empty host normalized with tls", ":7332", "", true, "https://127.0.0.1:7332"},
		{"already url kept with prefix", "http://127.0.0.1:7331/mindfs", "/mindfs", false, "http://127.0.0.1:7331/mindfs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := localLoopbackBaseURL(tc.addr, tc.prefix, tc.useTLS); got != tc.want {
				t.Fatalf("localLoopbackBaseURL(%q, %q, %v) = %q, want %q", tc.addr, tc.prefix, tc.useTLS, got, tc.want)
			}
		})
	}
}

func TestNewAgentRouterWorkerFetchesControllerNodesInsteadOfEmptyLocalStore(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok:" + r.URL.Path))
	}))
	defer remote.Close()

	controller := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/nodes" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"id":"fn","name":"fn","relayUrl":"` + remote.URL + `","role":"worker"}]`))
			return
		}
		http.NotFound(w, r)
	}))
	defer controller.Close()

	emptyNodes, err := nodes.NewStoreAt(t.TempDir() + "/nodes.json")
	if err != nil {
		t.Fatalf("nodes store: %v", err)
	}
	wm := newWorkspaceManager(context.Background(), sharedServices{
		agentPrimaryURL: controller.URL,
	})
	wm.SetRole(nodeinfo.RoleWorker)
	appCtx := &api.AppContext{Nodes: emptyNodes}

	router, err := wm.newAgentRouter(appCtx, nil)
	if err != nil {
		t.Fatalf("newAgentRouter(worker): %v", err)
	}
	resp, err := router.DoNode(context.Background(), "u1", "fn", http.MethodGet, "/api/ping", nil)
	if err != nil {
		t.Fatalf("worker DoNode via controller /api/nodes: %v", err)
	}
	if resp.StatusCode != http.StatusOK || string(resp.Body) != "ok:/api/ping" {
		t.Fatalf("worker DoNode resp = %d %q", resp.StatusCode, resp.Body)
	}
}

func TestNewAgentRouterEdgeOfflineDegradesToLocalReplica(t *testing.T) {
	store, err := nodes.NewStoreAt(t.TempDir() + "/nodes.json")
	if err != nil {
		t.Fatalf("nodes store: %v", err)
	}
	if err := store.Replace([]nodes.NodeConnection{
		{ID: "home", Name: "home", URL: "https://home.example/mindfs", Role: "controller"},
		{ID: "pc", Name: "pc", RelayURL: "https://home.example/mindfs/relay/pc", Role: "edge", Remote: true},
	}); err != nil {
		t.Fatalf("seed nodes: %v", err)
	}

	wm := newWorkspaceManager(context.Background(), sharedServices{
		agentPrimaryURL: "http://controller.invalid",
	})
	wm.SetRole(nodeinfo.RoleEdge)
	wm.SetNodeIdentity("pc", "pc")
	appCtx := &api.AppContext{Nodes: store}
	localHandler := &api.HTTPHandler{
		AppContext: appCtx,
		NodeRole:   nodeinfo.RoleEdge,
		NodeID:     "pc",
		NodeName:   "pc",
	}

	mode := controlsync.ModeOfflineLocal
	router, err := wm.newAgentRouterWithMode(appCtx, localHandler, func() controlsync.Mode { return mode })
	if err != nil {
		t.Fatalf("newAgentRouter(edge): %v", err)
	}
	resp, err := router.DoControlPlane(context.Background(), "u1", http.MethodGet, "/api/nodes", nil)
	if err != nil {
		t.Fatalf("edge offline DoControlPlane: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("edge offline /api/nodes status = %d, body=%s", resp.StatusCode, resp.Body)
	}
	var got []map[string]any
	if err := json.Unmarshal(resp.Body, &got); err != nil {
		t.Fatalf("decode local replica /api/nodes: %v (body=%s)", err, resp.Body)
	}
	if len(got) == 0 || !strings.Contains(string(resp.Body), "pc") {
		t.Fatalf("unexpected local replica nodes: %s", resp.Body)
	}

	// Reconciling freezes control-plane writes with 409.
	mode = controlsync.ModeReconciling
	writeResp, err := router.DoControlPlane(context.Background(), "u1", http.MethodPut, "/api/nodes", []byte("[]"))
	if err != nil {
		t.Fatalf("edge reconciling write: %v", err)
	}
	if writeResp.StatusCode != http.StatusConflict {
		t.Fatalf("edge reconciling write status = %d, want 409", writeResp.StatusCode)
	}
}

func TestNewAgentRouterControllerServesControlPlaneInProcess(t *testing.T) {
	store, err := nodes.NewStoreAt(t.TempDir() + "/nodes.json")
	if err != nil {
		t.Fatalf("nodes store: %v", err)
	}
	if err := store.Replace([]nodes.NodeConnection{
		{ID: "home", Name: "home", URL: "https://home.example/mindfs", Role: "controller"},
	}); err != nil {
		t.Fatalf("seed nodes: %v", err)
	}
	wm := newWorkspaceManager(context.Background(), sharedServices{
		agentPrimaryURL: "http://controller.invalid",
	})
	wm.SetRole(nodeinfo.RoleController)
	wm.SetNodeIdentity("home", "home")
	appCtx := &api.AppContext{Nodes: store}
	localHandler := &api.HTTPHandler{
		AppContext: appCtx,
		NodeRole:   nodeinfo.RoleController,
		NodeID:     "home",
		NodeName:   "home",
	}

	router, err := wm.newAgentRouter(appCtx, localHandler)
	if err != nil {
		t.Fatalf("newAgentRouter(controller): %v", err)
	}
	resp, err := router.DoControlPlane(context.Background(), "u1", http.MethodGet, "/api/nodes", nil)
	if err != nil {
		t.Fatalf("controller DoControlPlane: %v", err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(resp.Body), "home") {
		t.Fatalf("controller DoControlPlane = %d %s", resp.StatusCode, resp.Body)
	}
}

// TestControllerLocalAgentNodesServesThroughRealRoutes pins the controller-local
// /local/api/agent/nodes path end to end: it enters through the real chi router,
// then routes through AgentRouter.DoControlPlane into the in-process
// LocalControlPlane dispatcher, which must strip the outer chi route context
// before re-entering h.Routes(). Without the strip, chi reuses the leaked
// RouteCtxKey (matched RoutePath "/nodes") and 404s /api/nodes even though the
// route exists — the "mindfs nodes returns 404 on the controller" regression.
func TestControllerLocalAgentNodesServesThroughRealRoutes(t *testing.T) {
	store, err := nodes.NewStoreAt(t.TempDir() + "/nodes.json")
	if err != nil {
		t.Fatalf("nodes store: %v", err)
	}
	if err := store.Replace([]nodes.NodeConnection{
		{ID: "home", Name: "home", URL: "https://home.example/mindfs", Role: "controller"},
	}); err != nil {
		t.Fatalf("seed nodes: %v", err)
	}
	wm := newWorkspaceManager(context.Background(), sharedServices{
		agentPrimaryURL: "http://controller.invalid",
	})
	wm.SetRole(nodeinfo.RoleController)
	wm.SetNodeIdentity("home", "home")
	appCtx := &api.AppContext{Nodes: store}
	localHandler := &api.HTTPHandler{
		AppContext:      appCtx,
		NodeRole:        nodeinfo.RoleController,
		NodeID:          "home",
		NodeName:        "home",
		LocalListenAddr: "127.0.0.1:7331",
	}
	router, err := wm.newAgentRouter(appCtx, localHandler)
	if err != nil {
		t.Fatalf("newAgentRouter(controller): %v", err)
	}
	localHandler.AgentRouter = router

	req := httptest.NewRequest(http.MethodGet, "/local/api/agent/nodes", nil)
	req.RemoteAddr = "127.0.0.1:50000"
	req.Host = "127.0.0.1:7331"
	rec := httptest.NewRecorder()
	localHandler.Routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("controller /local/api/agent/nodes = %d, body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"home"`) {
		t.Fatalf("unexpected node table: %s", body)
	}
}

// TestWireApprovalLedgerWiresGatewayApprovalCreator 钉住 /local/api/agent 的 L3 审批卡
// 装配：handler.ApprovalCreator 必须与审批账本一起注入，否则 L3 写操作 fail-closed 501。
func TestWireApprovalLedgerWiresGatewayApprovalCreator(t *testing.T) {
	appCtx := &api.AppContext{AccountDir: t.TempDir()}
	handler := &api.HTTPHandler{}
	wireApprovalLedger(appCtx, handler)
	if handler.Approvals == nil || appCtx.Approvals != handler.Approvals {
		t.Fatalf("approval store not shared: handler=%v appCtx=%v", handler.Approvals, appCtx.Approvals)
	}
	defer func() { _ = handler.Approvals.Close() }()
	if handler.ApprovalCreator == nil {
		t.Fatal("handler.ApprovalCreator not wired: L3 agent requests would fail_closed 501")
	}
}

func TestWireApprovalLedgerRecoversInterruptedExecutionOnStartup(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	appCtx := &api.AppContext{AccountDir: dir}
	handler := &api.HTTPHandler{}
	wireApprovalLedger(appCtx, handler)
	if handler.Approvals == nil {
		t.Fatal("approval store not wired")
	}
	created, err := handler.Approvals.Create(ctx, agentgw.ApprovalRequest{
		OriginNode: "pc-wsl", ActionKind: "session.delete", TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := handler.Approvals.Decide(ctx, "", created.ID, true, "", "browser"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if _, err := handler.Approvals.ExecuteApproved(ctx, "", created.ID); err == nil {
		t.Fatal("ExecuteApproved unexpectedly succeeded without a router")
	}
	if err := handler.Approvals.Close(); err != nil {
		t.Fatalf("close first store: %v", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "approvals", "action_approvals.db"))
	if err != nil {
		t.Fatalf("open fixture db: %v", err)
	}
	if _, err := db.Exec(`UPDATE action_approvals SET status = ? WHERE id = ?`, string(agentgw.ApprovalExecuting), created.ID); err != nil {
		db.Close()
		t.Fatalf("simulate crash: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close fixture db: %v", err)
	}

	handler2 := &api.HTTPHandler{}
	wireApprovalLedger(appCtx, handler2)
	if handler2.Approvals == nil {
		t.Fatal("restarted approval store not wired")
	}
	defer func() { _ = handler2.Approvals.Close() }()
	got, err := handler2.Approvals.Get(ctx, "", created.ID)
	if err != nil {
		t.Fatalf("Get recovered row: %v", err)
	}
	if got.Status != agentgw.ApprovalFailed || !strings.Contains(got.ExecutionError, "未知") {
		t.Fatalf("restarted row = %+v, want failed/unknown", got)
	}
}
