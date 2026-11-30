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
			if !strings.Contains(csp, "connect-src 'self'") {
				t.Fatalf("CSP = %q, want connect-src self", csp)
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
