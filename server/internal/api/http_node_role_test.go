package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/server/internal/nodeinfo"
)

// /health 是前端唯一能顺手学到「这台机器在控制面里是谁」的地方（探活同一个请求）。
// 主控据此把 relay 通道并回同一台设备的节点行；不带 instanceId 就永远配不上号。
func TestHealthReportsInstanceID(t *testing.T) {
	// 边控端现在是独立的 role=edge，不再是 control + 同步子角色。
	h := &HTTPHandler{NodeRole: nodeinfo.RoleEdge, InstanceID: "hasee"}

	for _, tc := range []struct {
		name       string
		instanceID string
		want       string
	}{
		{name: "edge reports identity", instanceID: "hasee", want: "hasee"},
		{name: "empty identity is omitted", instanceID: "", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.InstanceID = tc.instanceID
			rec := httptest.NewRecorder()
			h.handleHealth(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode /health: %v (%s)", err, rec.Body.String())
			}
			if body["ok"] != true || body["role"] != "edge" {
				t.Fatalf("/health = %v, want ok+role=edge", body)
			}
			got, _ := body["instanceId"].(string)
			if got != tc.want {
				t.Fatalf("instanceId = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHealthReportsVersionForClientUpdates(t *testing.T) {
	// worker 不提供控制面，/api/node-info 会 403；各客户端版本只能靠 /health 取。
	h := &HTTPHandler{NodeRole: nodeinfo.RoleWorker, Version: "v0.5.7-1000"}
	rec := httptest.NewRecorder()
	h.handleHealth(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /health: %v (%s)", err, rec.Body.String())
	}
	if got, _ := body["version"].(string); got != "v0.5.7-1000" {
		t.Fatalf("version = %q, want v0.5.7-1000", got)
	}

	h.Version = ""
	rec = httptest.NewRecorder()
	h.handleHealth(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	body = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /health: %v (%s)", err, rec.Body.String())
	}
	if _, ok := body["version"]; ok {
		t.Fatalf("empty version must be omitted, got %v", body)
	}
}

// 运行节点必须硬拒绝控制面，而数据面照常服务 —— 后者是它存在的全部理由。
// 前缀表本身在 nodeinfo 包里钉着，这里钉的是「守卫真的挂在路由上、真的生效」。
//
// 守卫直接测而不走 Routes()：corsMiddleware 会先解引用 AppContext，
// 裸 handler 没有它。
func TestWorkerRejectsControlPlaneAndKeepsDataPlane(t *testing.T) {
	h := &HTTPHandler{NodeRole: nodeinfo.RoleWorker}
	guard := h.rejectControlPlaneOnWorker(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	cases := []struct {
		path    string
		blocked bool
		why     string
	}{
		// 控制面：worker 一律 403。
		{"/api/users", true, "account table"},
		{"/api/auth/status", true, "login/accounts"},
		{"/api/preferences/cors", true, "preferences"},
		{"/api/prompts", true, "prompt library"},
		{"/api/nodes", true, "node table"},
		{"/api/node-info", true, "role self-description is control plane too"},
		{"/api/web-push/status", true, "web push subscriptions"},
		{"/api/pins", true, "置顶权威在主节点，worker 存一份就等于又分了一次片"},

		// 数据面：worker 必须放行，否则它什么也干不了。
		{"/health", false, "health check"},
		{"/ws", false, "websocket"},
		{"/api/dirs", false, "project list"},
		{"/api/tree", false, "file tree"},
		{"/api/file", false, "file read"},
		{"/api/tasks", false, "kanban tasks"},
		{"/api/prompts-extra", false, "segment boundary"},
		{"/api/agents", false, "agent runtime config stays on workers"},
		{"/api/agent-config", false, "agent config is this machine's own runtime"},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			guard.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
			blocked := rec.Code == http.StatusForbidden
			if blocked != tc.blocked {
				t.Fatalf("%s blocked=%v (%d), want blocked=%v — %s", tc.path, blocked, rec.Code, tc.blocked, tc.why)
			}
		})
	}
}

// 默认角色必须等于改造前的行为：零值 "" / 旧值 control = controller，不配置就不能变。
// edge 同样提供控制面（副本/代理），不能被当成 worker 拦掉。
func TestControllerRoleIsTheDefault(t *testing.T) {
	for _, role := range []nodeinfo.Role{"", nodeinfo.RoleControl, nodeinfo.RoleController, "unknown-value", nodeinfo.RoleEdge} {
		h := &HTTPHandler{NodeRole: role}
		rec := httptest.NewRecorder()
		h.rejectControlPlaneOnWorker(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
		if rec.Code == http.StatusForbidden {
			t.Fatalf("role %q must behave like controller/edge, but /api/nodes was blocked", role)
		}
	}
}

// worker 不提供前端：给明确的 403，而不是 StaticDir 为空后落到
// renderFallbackFrontend 输出一张「前端资源缺失」的提示页 —— 那张页
// 会让用户以为是装坏了，而实际上是这台机器按配置就不提供 UI。
func TestWorkerFrontendIsForbidden(t *testing.T) {
	h := &HTTPHandler{NodeRole: nodeinfo.RoleWorker}
	rec := httptest.NewRecorder()
	h.handleFrontend(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("worker GET / = %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "node_is_worker") {
		t.Fatalf("worker GET / body = %s, want it to say node_is_worker", rec.Body.String())
	}
}

// /health 从纯文本 "ok" 改成 JSON（顺带报角色）。前端要靠它区分
// 「对面挂了」和「对面是运行节点，本来就不提供 UI」。
func TestHealthReportsRole(t *testing.T) {
	for _, tc := range []struct {
		role nodeinfo.Role
		want string
	}{
		{nodeinfo.RoleControl, "controller"}, // 旧值归一成 controller
		{nodeinfo.RoleController, "controller"},
		{nodeinfo.RoleWorker, "worker"},
		{nodeinfo.RoleEdge, "edge"},
		{"", "controller"}, // 零值归一成 controller
	} {
		h := &HTTPHandler{NodeRole: tc.role}
		rec := httptest.NewRecorder()
		h.handleHealth(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("role %q: health = %d, want 200", tc.role, rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, `"ok":true`) || !strings.Contains(body, `"role":"`+tc.want+`"`) {
			t.Fatalf("role %q: health body = %s, want ok:true + role %q", tc.role, body, tc.want)
		}
		// 旧字符串 control 在一个发布周期内仍要能读到。
		if tc.want == "controller" && !strings.Contains(body, `"legacyRole":"control"`) {
			t.Fatalf("role %q: health body = %s, want legacyRole=control", tc.role, body)
		}
	}
}

// /api/node-info 报 static=false 时前端就不给「打开网页」入口 ——
// 比让用户点了撞 403 好。
func TestNodeInfoReportsStaticAvailability(t *testing.T) {
	h := &HTTPHandler{NodeRole: nodeinfo.RoleWorker}
	rec := httptest.NewRecorder()
	h.handleNodeInfo(rec, httptest.NewRequest(http.MethodGet, "/api/node-info", nil))
	if !strings.Contains(rec.Body.String(), `"static":false`) {
		t.Fatalf("node-info body = %s, want static:false when StaticDir is empty", rec.Body.String())
	}

	h = &HTTPHandler{NodeRole: nodeinfo.RoleController, StaticDir: "/srv/web"}
	rec = httptest.NewRecorder()
	h.handleNodeInfo(rec, httptest.NewRequest(http.MethodGet, "/api/node-info", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `"static":true`) || !strings.Contains(body, `"role":"controller"`) {
		t.Fatalf("node-info body = %s, want static:true + role controller", body)
	}
}

// 前端删掉 local 伪节点后，「我是谁」只能来自 node-info：id 参与 scope 键，
// 缺了它页面会把本机当成一个陌生节点；name 是托盘/标题的展示来源。
func TestNodeInfoReportsSelfIdentity(t *testing.T) {
	h := &HTTPHandler{NodeRole: nodeinfo.RoleControl, NodeID: " pc-win ", NodeName: "书房 PC"}
	rec := httptest.NewRecorder()
	h.handleNodeInfo(rec, httptest.NewRequest(http.MethodGet, "/api/node-info", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `"id":"pc-win"`) || !strings.Contains(body, `"name":"书房 PC"`) {
		t.Fatalf("node-info body = %s, want trimmed id pc-win + name 书房 PC", body)
	}
}
