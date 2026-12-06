package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/server/internal/nodeinfo"
)

// worker 没有 staticDir（GET / 是 403），回环身份页必须仍然可达。
func TestLocalConsoleServedOnWorkerLoopback(t *testing.T) {
	h := &HTTPHandler{
		AppContext:      &AppContext{},
		NodeRole:        nodeinfo.RoleWorker,
		LocalListenAddr: "127.0.0.1:7433",
	}
	for _, path := range []string{"/local", "/local/"} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.Routes().ServeHTTP(rec, localRequest(http.MethodGet, path, ""))
			if rec.Code != http.StatusOK {
				t.Fatalf("code = %d body=%s", rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
				t.Fatalf("Content-Type = %q, want text/html", ct)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
			csp := rec.Header().Get("Content-Security-Policy")
			for _, directive := range []string{
				"connect-src 'self'",
				"base-uri 'none'",
				"frame-ancestors 'none'",
			} {
				if !strings.Contains(csp, directive) {
					t.Fatalf("CSP = %q, want %q", csp, directive)
				}
			}
			body := rec.Body.String()
			for _, endpoint := range []string{
				"api/status",
				"api/profiles",
				"api/profiles/activate",
				"api/restart",
				"api/transfer/accept",
				"X-MindFS-Local",
			} {
				if !strings.Contains(body, endpoint) {
					t.Fatalf("page missing %q", endpoint)
				}
			}
			if strings.Contains(strings.ToLower(body), "token") {
				t.Fatal("page must not embed tokens")
			}
			for _, external := range []string{"http://", "https://", "<link", "<script src"} {
				if strings.Contains(body, external) {
					t.Fatalf("page must be self-contained, found %q", external)
				}
			}
		})
	}
}

// 三个写动作都会中断当前工作（重启/切换身份/交接），必须有浏览器二次确认；
// 取消时 confirm 后的 return 保证请求根本不会发出。
// worker 上「薄壳 + /local/api」必须整套可用。
//
// 只钉页面会漏掉最要命的那种坏法：页面 200 返回、脚本里的每个 api 调用都被守卫或
// LocalAdmin 缺失挡掉，入口看着在、实际点不动。A 方案的价值就是「worker 上这个入口
// 真能用」，所以页面与 API 要在同一个用例里一起钉。
// StaticDir 留空是在复现 worker 的真实形态（不带 web/dist）。
func TestLocalConsoleUsableOnWorker(t *testing.T) {
	admin := &fakeLocalAdmin{status: LocalStatus{
		Profile: LocalProfileStatus{Name: "home", Source: "active", ConfigPath: "/home/nnb/.config/mindfs/config.json"},
		Role:    "worker",
		Version: "1.2.3",
		Addr:    "127.0.0.1:7331",
	}}
	h := &HTTPHandler{
		AppContext:      &AppContext{},
		NodeRole:        nodeinfo.RoleWorker,
		LocalAdmin:      admin,
		LocalListenAddr: "127.0.0.1:7331",
	}

	t.Run("thin shell loads without web/dist", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, localRequest(http.MethodGet, "/local/", ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("code = %d, want 200", rec.Code)
		}
		body := rec.Body.String()
		// api() 走相对路径（'api/status'），所以带部署前缀的构建也能解析到正确的
		// /local/api/*；断言相对形式，别把它钉成绝对路径。
		for _, want := range []string{"<html", "MindFS", "api/status", "X-MindFS-Local"} {
			if !strings.Contains(body, want) {
				t.Fatalf("thin shell missing %q:\n%s", want, body)
			}
		}
	})

	// 页面里那两个 api 调用必须真的通，否则薄壳只是个会渲染的骨架。
	t.Run("local api works on worker", func(t *testing.T) {
		for _, path := range []string{"/local/api/status", "/local/api/profiles"} {
			rec := httptest.NewRecorder()
			h.Routes().ServeHTTP(rec, localRequest(http.MethodGet, path, ""))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: code = %d, want 200 (body=%s)", path, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), `"name":"home"`) {
				t.Fatalf("%s: body = %s", path, rec.Body.String())
			}
		}
	})

	// 开薄壳不等于放松守卫：回环 403 与 Host 校验必须原样生效。
	t.Run("guard still blocks non-loopback", func(t *testing.T) {
		r := localRequest(http.MethodGet, "/local/api/status", "")
		r.RemoteAddr = "192.168.1.9:4000"
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, r)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("code = %d, want 403", rec.Code)
		}
	})

	t.Run("guard still blocks foreign host", func(t *testing.T) {
		r := localRequest(http.MethodGet, "/local/api/status", "")
		r.Host = "evil.example.com"
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, r)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("code = %d, want 403", rec.Code)
		}
	})

	// worker 依然不提供完整前端：/local 能开，GET / 必须还是 403 node_is_worker。
	// 这条钉住「兜底薄壳」没有顺带把 ServesUI 的边界一起放开。
	t.Run("worker still refuses full frontend", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, localRequest(http.MethodGet, "/", ""))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("code = %d, want 403", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "node_is_worker") {
			t.Fatalf("body = %s, want node_is_worker", rec.Body.String())
		}
	})
}

func TestLocalConsoleConfirmsDestructiveWrites(t *testing.T) {
	body := localConsoleHTML
	if n := strings.Count(body, "if (!window.confirm("); n != 3 {
		t.Fatalf("confirm count = %d, want one per write action", n)
	}
	if !strings.Contains(body, ")) return;") {
		t.Fatal("confirm 取消后必须直接 return，不能继续发请求")
	}
	for _, msg := range []string{
		"会重启本机服务并可能中断正在进行的回合",
		"重启本机服务会中断正在进行的回合",
		"接受交接会变更本机身份",
	} {
		if !strings.Contains(body, msg) {
			t.Fatalf("confirm message missing %q", msg)
		}
	}
	for _, path := range []string{"api/profiles/activate", "api/restart", "api/transfer/accept"} {
		idx := strings.Index(body, "'POST', '"+path+"'")
		if idx < 0 {
			t.Fatalf("write path %q missing", path)
		}
		confirm := strings.LastIndex(body[:idx], "if (!window.confirm(")
		if confirm < 0 || idx-confirm > 500 {
			t.Fatalf("write %q has no nearby confirm (distance %d)", path, idx-confirm)
		}
	}
}

func TestLocalConsoleWorksUnderDeployPrefix(t *testing.T) {
	h := &HTTPHandler{AppContext: &AppContext{}, LocalListenAddr: "127.0.0.1:7433"}
	rec := httptest.NewRecorder()
	StripDeployPrefix("/mindfs", h.Routes()).ServeHTTP(rec, localRequest(http.MethodGet, "/mindfs/local/", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestLocalConsoleRejectsNonLoopback(t *testing.T) {
	h := &HTTPHandler{AppContext: &AppContext{}, LocalListenAddr: "127.0.0.1:7433"}
	r := localRequest(http.MethodGet, "/local/", "")
	r.RemoteAddr = "192.168.1.9:4000"
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("code = %d, want 403", rec.Code)
	}
}

func TestLocalConsoleRejectsForeignHost(t *testing.T) {
	h := &HTTPHandler{AppContext: &AppContext{}, LocalListenAddr: "127.0.0.1:7433"}
	r := localRequest(http.MethodGet, "/local/", "")
	r.Host = "evil.example.com"
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("code = %d, want 403", rec.Code)
	}
}
