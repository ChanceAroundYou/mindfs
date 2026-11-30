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
