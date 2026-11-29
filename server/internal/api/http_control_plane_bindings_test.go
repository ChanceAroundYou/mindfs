package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodeinfo"
)

func bindingTestAPIStore(t *testing.T) *controlsync.Store {
	t.Helper()
	store, err := controlsync.Open(filepath.Join(t.TempDir(), "control_sync.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return now })
	return store
}

func bindingTestHandler(store ControlPlaneBindingService, role nodeinfo.Role) *HTTPHandler {
	return &HTTPHandler{
		AppContext:           &AppContext{},
		NodeRole:             role,
		ControlPlaneBindings: store,
	}
}

func bindingClaimRequest(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/control-plane/bindings/claim", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func bindingDecode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return out
}

// handler 级全流程：同一套路由 + 真 Store，钉住 200/幂等/409/takeover/403。
// HTTP claim 端点必须关闭：启动 claim 直接走 store，运行期换主只走 transfer commit。
func TestControlPlaneBindingClaimHTTPDisabled(t *testing.T) {
	store := bindingTestAPIStore(t)
	h := bindingTestHandler(store, nodeinfo.RoleController)
	routes := h.Routes()
	for _, body := range []string{
		`{"account_id":"u_1","controller_id":"home","controller_instance_id":"inst-a"}`,
		`{"account_id":"u_1","controller_id":"home","controller_instance_id":"inst-a","takeover":true}`,
		`not-json`,
	} {
		if rec := serveHTTP(routes, bindingClaimRequest(body)); rec.Code != http.StatusForbidden {
			t.Fatalf("claim body=%s code=%d body=%s", body, rec.Code, rec.Body.String())
		}
	}
	if list, _ := store.ListBindings(t.Context()); len(list) != 0 {
		t.Fatalf("HTTP claim 写了绑定表：%v", list)
	}
	if _, err := store.ClaimBinding(t.Context(), controlsync.ClaimRequest{
		AccountID: "u_1", ControllerID: "home", ControllerInstanceID: "inst-a",
	}); err != nil {
		t.Fatalf("seed binding: %v", err)
	}
	if rec := serveHTTP(routes, httptest.NewRequest(http.MethodGet, "/api/control-plane/bindings", nil)); rec.Code != http.StatusOK {
		t.Fatalf("列表 code=%d body=%s", rec.Code, rec.Body.String())
	} else {
		list := bindingDecode(t, rec)["bindings"].([]any)
		if len(list) != 1 || list[0].(map[string]any)["account_id"] != "u_1" {
			t.Fatalf("列表 body=%v", bindingDecode(t, rec))
		}
	}
}

func TestControlPlaneBindingsRejectNonControllers(t *testing.T) {
	store := bindingTestAPIStore(t)
	for _, role := range []nodeinfo.Role{nodeinfo.RoleWorker, nodeinfo.RoleEdge} {
		h := bindingTestHandler(store, role)
		for _, req := range []*http.Request{
			httptest.NewRequest(http.MethodGet, "/api/control-plane/bindings", nil),
			bindingClaimRequest(`{"account_id":"u_1","controller_id":"home","controller_instance_id":"inst"}`),
		} {
			if rec := serveHTTP(h.Routes(), req); rec.Code != http.StatusForbidden {
				t.Fatalf("role=%s path=%s code=%d，应为 403", role, req.URL.Path, rec.Code)
			}
		}
	}
	if list, err := store.ListBindings(t.Context()); err != nil || len(list) != 0 {
		t.Fatalf("非 controller 却写了绑定：%v %v", list, err)
	}
}

type stubFeed struct{}

func (stubFeed) Head(context.Context) (controlsync.HeadInfo, error) {
	return controlsync.HeadInfo{HeadRev: 7, SchemaVersion: controlsync.SyncSchemaVersion}, nil
}

func (stubFeed) Page(context.Context, int64, int) ([]controlsync.RemoteChange, int64, error) {
	return nil, 7, nil
}

func pairingHeadRoutes(h *HTTPHandler) http.Handler {
	r := chi.NewRouter()
	// 直接挂 handler：签名 token 中间件的覆盖在 http_control_sync_auth_test.go，
	// 这里只验证握手里的 claim 契约。
	r.Get("/api/control-sync/head", h.handleControlSyncHead)
	return r
}

func bindingHeadRequest(headers map[string]string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/api/control-sync/head", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

// /head 上的 claim 头不在签名覆盖内，必须整体拒绝，且不能触碰绑定表。
func TestPairingHeadClaimHeadersRejected(t *testing.T) {
	store := bindingTestAPIStore(t)
	h := bindingTestHandler(store, nodeinfo.RoleController)
	h.ControlSyncFeed = stubFeed{}
	routes := pairingHeadRoutes(h)

	if rec := serveHTTP(routes, bindingHeadRequest(nil)); rec.Code != http.StatusOK {
		t.Fatalf("旧配对 code=%d body=%s", rec.Code, rec.Body.String())
	}
	headers := map[string]string{
		"X-MindFS-Controller-ID":         "home",
		"X-MindFS-Controller-Instance":   "inst-a",
		"X-MindFS-Controller-Generation": "3",
		"X-MindFS-Accounts":              "u_1,u_2",
	}
	if rec := serveHTTP(routes, bindingHeadRequest(headers)); rec.Code != http.StatusConflict {
		t.Fatalf("claim 头 code=%d body=%s", rec.Code, rec.Body.String())
	} else if body := bindingDecode(t, rec); body["error"] != "claim_headers_disabled" {
		t.Fatalf("claim 头 body=%v", body)
	}
	if list, _ := store.ListBindings(t.Context()); len(list) != 0 {
		t.Fatalf("claim 头触碰了绑定表：%v", list)
	}
	broken := map[string]string{"X-MindFS-Accounts": "u_3"}
	if rec := serveHTTP(routes, bindingHeadRequest(broken)); rec.Code != http.StatusBadRequest {
		t.Fatalf("残缺 claim 头 code=%d body=%s", rec.Code, rec.Body.String())
	}
}
