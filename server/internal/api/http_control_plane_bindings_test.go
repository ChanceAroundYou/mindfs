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
func TestControlPlaneBindingHandlers(t *testing.T) {
	store := bindingTestAPIStore(t)
	h := bindingTestHandler(store, nodeinfo.RoleController)
	routes := h.Routes()

	post := func(body string) *httptest.ResponseRecorder {
		return serveHTTP(routes, bindingClaimRequest(body))
	}
	const base = `"controller_id":"home","controller_instance_id":"inst-a"`
	if rec := post(`{"account_id":"u_1",` + base + `}`); rec.Code != http.StatusOK {
		t.Fatalf("首次 claim code=%d body=%s", rec.Code, rec.Body.String())
	} else if gen := bindingDecode(t, rec)["generation"]; gen != float64(1) {
		t.Fatalf("首次 generation=%v", gen)
	}
	if rec := post(`{"account_id":"u_1",` + base + `,"generation":4}`); rec.Code != http.StatusOK {
		t.Fatalf("幂等 claim code=%d body=%s", rec.Code, rec.Body.String())
	} else if gen := bindingDecode(t, rec)["generation"]; gen != float64(4) {
		t.Fatalf("幂等 generation=%v", gen)
	}
	if rec := post(`{"account_id":"u_1","controller_id":"hasee","controller_instance_id":"inst-b"}`); rec.Code != http.StatusConflict {
		t.Fatalf("异 controller code=%d body=%s", rec.Code, rec.Body.String())
	} else {
		body := bindingDecode(t, rec)
		if body["error"] != "controller_conflict" {
			t.Fatalf("冲突 body=%v", body)
		}
		if owner := body["binding"].(map[string]any)["controller_id"]; owner != "home" {
			t.Fatalf("冲突未回当前持有者：%v", owner)
		}
		if strings.Contains(rec.Body.String(), "token") || strings.Contains(rec.Body.String(), "password") {
			t.Fatalf("绑定响应泄漏凭据：%s", rec.Body.String())
		}
	}
	// 租约未过期的 takeover 仍 409。
	if rec := post(`{"account_id":"u_1","controller_id":"hasee","controller_instance_id":"inst-b","takeover":true}`); rec.Code != http.StatusConflict {
		t.Fatalf("未过期 takeover code=%d body=%s", rec.Code, rec.Body.String())
	}
	// 推进注入时钟后接管：generation 严格 +1。
	store.SetClock(func() time.Time { return time.Date(2026, 12, 1, 13, 0, 0, 0, time.UTC) })
	if rec := post(`{"account_id":"u_1","controller_id":"hasee","controller_instance_id":"inst-b","generation":4,"takeover":true}`); rec.Code != http.StatusOK {
		t.Fatalf("接管 code=%d body=%s", rec.Code, rec.Body.String())
	} else {
		body := bindingDecode(t, rec)
		if body["generation"] != float64(5) || body["previous_controller"] != "home" {
			t.Fatalf("接管 body=%v", body)
		}
	}
	for _, bad := range []string{
		`{"controller_id":"home","controller_instance_id":"inst"}`,
		`{"account_id":"u_2","controller_instance_id":"inst"}`,
		`{"account_id":"u_2","controller_id":"home"}`,
		`not-json`,
	} {
		if rec := post(bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("缺参 body=%s code=%d", bad, rec.Code)
		}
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

// 配对冲突必须发生在 probe 成功之前：409 时不能有 head 结果。
func TestPairingHeadClaimContract(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store := bindingTestAPIStore(t)
	h := bindingTestHandler(store, nodeinfo.RoleController)
	h.ControlSyncFeed = stubFeed{}
	routes := pairingHeadRoutes(h)

	// 旧 edge：没有任何 claim 头，head 照常返回，绑定表不动。
	if rec := serveHTTP(routes, bindingHeadRequest(nil)); rec.Code != http.StatusOK {
		t.Fatalf("旧配对 code=%d body=%s", rec.Code, rec.Body.String())
	} else if head := bindingDecode(t, rec); head["head_rev"] != float64(7) {
		t.Fatalf("旧配对 head=%v", head)
	}
	if list, _ := store.ListBindings(t.Context()); len(list) != 0 {
		t.Fatalf("旧配对触碰了绑定表：%v", list)
	}

	headers := map[string]string{
		"X-MindFS-Controller-ID":         "home",
		"X-MindFS-Controller-Instance":   "inst-a",
		"X-MindFS-Controller-Generation": "3",
		"X-MindFS-Accounts":              "u_1,u_2",
	}
	if rec := serveHTTP(routes, bindingHeadRequest(headers)); rec.Code != http.StatusOK {
		t.Fatalf("带 claim 的配对 code=%d body=%s", rec.Code, rec.Body.String())
	}
	if list, _ := store.ListBindings(t.Context()); len(list) != 2 {
		t.Fatalf("claim 未落地：%v", list)
	}

	// 另一个 controller 想接管同一批账户：409，不返回 head。
	conflict := map[string]string{
		"X-MindFS-Controller-ID":       "hasee",
		"X-MindFS-Controller-Instance": "inst-b",
		"X-MindFS-Accounts":            "u_1",
	}
	if rec := serveHTTP(routes, bindingHeadRequest(conflict)); rec.Code != http.StatusConflict {
		t.Fatalf("配对冲突 code=%d body=%s", rec.Code, rec.Body.String())
	} else if body := bindingDecode(t, rec); body["error"] != "controller_conflict" || body["binding"] == nil {
		t.Fatalf("配对冲突 body=%v", body)
	}
	// 租约过期 + 显式 takeover 才放行。
	store.SetClock(func() time.Time { return now.Add(25 * time.Hour) })
	conflict["X-MindFS-Takeover"] = "1"
	conflict["X-MindFS-Controller-Generation"] = "3"
	if rec := serveHTTP(routes, bindingHeadRequest(conflict)); rec.Code != http.StatusOK {
		t.Fatalf("过期接管配对 code=%d body=%s", rec.Code, rec.Body.String())
	}
	// 身份头缺一项：400，不能静默跳过 claim。
	broken := map[string]string{"X-MindFS-Accounts": "u_3"}
	if rec := serveHTTP(routes, bindingHeadRequest(broken)); rec.Code != http.StatusBadRequest {
		t.Fatalf("残缺 claim 头 code=%d body=%s", rec.Code, rec.Body.String())
	}
}
