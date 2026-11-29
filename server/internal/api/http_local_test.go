package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/internal/profile"
)

type fakeLocalAdmin struct {
	status LocalStatus
	err    error

	validated     []string
	validateErr   error
	activateName  string
	activateForce bool
	activateRest  bool
	activateErr   error
	restartReason string
	restartErr    error
	acceptReq     LocalTransferAcceptRequest
	acceptErr     error
}

func (f *fakeLocalAdmin) Status(context.Context) (LocalStatus, error) {
	return f.status, f.err
}

func (f *fakeLocalAdmin) ListProfiles(context.Context) ([]profile.Profile, error) {
	return []profile.Profile{{Name: "home", Active: true}}, f.err
}

func (f *fakeLocalAdmin) ValidateProfile(_ context.Context, name string) error {
	f.validated = append(f.validated, name)
	return f.validateErr
}

func (f *fakeLocalAdmin) ActivateProfile(_ context.Context, name string, force, restart bool) (LocalActivateResult, error) {
	f.activateName, f.activateForce, f.activateRest = name, force, restart
	return LocalActivateResult{Name: name, RestartRequested: restart}, f.activateErr
}

func (f *fakeLocalAdmin) Restart(_ context.Context, reason string) (LocalRestartResult, error) {
	f.restartReason = reason
	return LocalRestartResult{Restarting: true, RestartStrategy: "spawn"}, f.restartErr
}

func (f *fakeLocalAdmin) AcceptTransfer(_ context.Context, req LocalTransferAcceptRequest) (LocalTransferAcceptResult, error) {
	f.acceptReq = req
	return LocalTransferAcceptResult{TransferID: req.TransferID, State: "standby"}, f.acceptErr
}

func localTestHandler(admin LocalAdmin) *HTTPHandler {
	return &HTTPHandler{
		AppContext:      &AppContext{},
		LocalAdmin:      admin,
		LocalListenAddr: "127.0.0.1:7433",
	}
}

func localRequest(method, target, body string) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:45678"
	r.Host = "127.0.0.1:7433"
	return r
}

func withLocalWriteHeaders(r *http.Request) *http.Request {
	r.Header.Set("X-MindFS-Local", "1")
	r.Header.Set("Content-Type", "application/json")
	return r
}

func TestLocalStatusRequiresLoopback(t *testing.T) {
	h := localTestHandler(&fakeLocalAdmin{})
	r := localRequest(http.MethodGet, "/local/api/status", "")
	r.RemoteAddr = "192.168.1.9:4000"
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("code = %d, want 403", rec.Code)
	}
}

func TestLocalStatusRejectsDNSRebindingHost(t *testing.T) {
	h := localTestHandler(&fakeLocalAdmin{})
	r := localRequest(http.MethodGet, "/local/api/status", "")
	r.Host = "evil.example.com"
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("code = %d, want 403", rec.Code)
	}
}

func TestLocalStatusOKAndNoStore(t *testing.T) {
	admin := &fakeLocalAdmin{status: LocalStatus{
		Profile: LocalProfileStatus{Name: "home", Source: "active", ConfigPath: "/x/config.json"},
		Role:    "controller",
		Version: "1.2.3",
	}}
	h := localTestHandler(admin)
	r := localRequest(http.MethodGet, "/local/api/status", "")
	r.Host = "localhost:7433"
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("local admin must not emit CORS, got %q", got)
	}
	if !strings.Contains(rec.Body.String(), `"name":"home"`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestLocalWriteGuards(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*http.Request)
		want   int
		admin  *fakeLocalAdmin
	}{
		{
			name:   "missing local header",
			mutate: func(r *http.Request) { r.Header.Set("Content-Type", "application/json") },
			want:   http.StatusForbidden,
		},
		{
			name: "cross-site fetch metadata",
			mutate: func(r *http.Request) {
				withLocalWriteHeaders(r)
				r.Header.Set("Sec-Fetch-Site", "cross-site")
			},
			want: http.StatusForbidden,
		},
		{
			name: "cross-origin header",
			mutate: func(r *http.Request) {
				withLocalWriteHeaders(r)
				r.Header.Set("Origin", "http://evil.example.com")
			},
			want: http.StatusForbidden,
		},
		{
			name: "non-json content type",
			mutate: func(r *http.Request) {
				r.Header.Set("X-MindFS-Local", "1")
				r.Header.Set("Content-Type", "text/plain")
			},
			want: http.StatusForbidden,
		},
		{
			name: "same-origin json allowed",
			mutate: func(r *http.Request) {
				withLocalWriteHeaders(r)
				r.Header.Set("Sec-Fetch-Site", "same-origin")
				r.Header.Set("Origin", "http://127.0.0.1:7433")
			},
			want: http.StatusOK,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			admin := &fakeLocalAdmin{}
			h := localTestHandler(admin)
			r := localRequest(http.MethodPost, "/local/api/restart", `{"reason":"test"}`)
			tt.mutate(r)
			rec := httptest.NewRecorder()
			h.Routes().ServeHTTP(rec, r)
			if rec.Code != tt.want {
				t.Fatalf("code = %d, want %d body=%s", rec.Code, tt.want, rec.Body.String())
			}
		})
	}
}

func TestLocalActivateDefaultsRestartAndPassesForce(t *testing.T) {
	admin := &fakeLocalAdmin{}
	h := localTestHandler(admin)
	r := withLocalWriteHeaders(localRequest(http.MethodPost, "/local/api/profiles/activate", `{"name":"worker","force":true}`))
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body.String())
	}
	if admin.activateName != "worker" || !admin.activateForce || !admin.activateRest {
		t.Fatalf("activate args = %q force=%t restart=%t", admin.activateName, admin.activateForce, admin.activateRest)
	}
}

func TestLocalActivateRestartFalse(t *testing.T) {
	admin := &fakeLocalAdmin{}
	h := localTestHandler(admin)
	r := withLocalWriteHeaders(localRequest(http.MethodPost, "/local/api/profiles/activate", `{"name":"worker","restart":false}`))
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body.String())
	}
	if admin.activateRest {
		t.Fatal("restart should be false when explicitly set")
	}
}

func TestLocalErrorMapping(t *testing.T) {
	tests := []struct {
		name  string
		admin *fakeLocalAdmin
		path  string
		body  string
		want  int
	}{
		{name: "missing profile", admin: &fakeLocalAdmin{activateErr: ErrLocalProfileNotFound}, path: "/local/api/profiles/activate", body: `{"name":"nope"}`, want: http.StatusUnprocessableEntity},
		{name: "invalid profile", admin: &fakeLocalAdmin{validateErr: ErrLocalProfileInvalid}, path: "/local/api/profiles/nope/validate", body: `{}`, want: http.StatusUnprocessableEntity},
		{name: "explicit config", admin: &fakeLocalAdmin{activateErr: ErrLocalProfileExplicit}, path: "/local/api/profiles/activate", body: `{"name":"home"}`, want: http.StatusConflict},
		{name: "busy without force", admin: &fakeLocalAdmin{activateErr: ErrLocalBusy}, path: "/local/api/profiles/activate", body: `{"name":"home"}`, want: http.StatusConflict},
		{name: "manual restart", admin: &fakeLocalAdmin{restartErr: ErrLocalManualRestart}, path: "/local/api/restart", body: `{"reason":"x"}`, want: http.StatusConflict},
		{name: "transfer invalid", admin: &fakeLocalAdmin{acceptErr: ErrLocalTransferInvalid}, path: "/local/api/transfer/accept", body: `{"controller_url":"http://127.0.0.1:7331","transfer_id":"tr_1"}`, want: http.StatusBadRequest},
		{name: "transfer busy", admin: &fakeLocalAdmin{acceptErr: ErrLocalTransferBusy}, path: "/local/api/transfer/accept", body: `{"controller_url":"http://127.0.0.1:7331","transfer_id":"tr_1"}`, want: http.StatusConflict},
		{name: "transfer retryable", admin: &fakeLocalAdmin{acceptErr: ErrLocalTransferRetryable}, path: "/local/api/transfer/accept", body: `{"controller_url":"http://127.0.0.1:7331","transfer_id":"tr_1"}`, want: http.StatusConflict},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := localTestHandler(tt.admin)
			r := withLocalWriteHeaders(localRequest(http.MethodPost, tt.path, tt.body))
			rec := httptest.NewRecorder()
			h.Routes().ServeHTTP(rec, r)
			if rec.Code != tt.want {
				t.Fatalf("code = %d, want %d body=%s", rec.Code, tt.want, rec.Body.String())
			}
		})
	}
}

func TestLocalTransferAcceptValidatesAndForwards(t *testing.T) {
	admin := &fakeLocalAdmin{}
	h := localTestHandler(admin)
	body := `{"controller_url":" http://127.0.0.1:7331/mindfs ","transfer_id":" tr_1 ","wait_seconds":5,"force":true}`
	r := withLocalWriteHeaders(localRequest(http.MethodPost, "/local/api/transfer/accept", body))
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body.String())
	}
	if admin.acceptReq.ControllerURL != "http://127.0.0.1:7331/mindfs" || admin.acceptReq.TransferID != "tr_1" ||
		admin.acceptReq.WaitSeconds != 5 || !admin.acceptReq.Force {
		t.Fatalf("accept request = %+v", admin.acceptReq)
	}

	bad := withLocalWriteHeaders(localRequest(http.MethodPost, "/local/api/transfer/accept", `{"controller_url":"","transfer_id":""}`))
	rec = httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, bad)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty request code = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestLocalActivateRejectsBadJSON(t *testing.T) {
	h := localTestHandler(&fakeLocalAdmin{})
	r := withLocalWriteHeaders(localRequest(http.MethodPost, "/local/api/profiles/activate", `{`))
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", rec.Code)
	}
}

func TestLocalProfilesList(t *testing.T) {
	h := localTestHandler(&fakeLocalAdmin{})
	r := localRequest(http.MethodGet, "/local/api/profiles", "")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"profiles"`) || !strings.Contains(rec.Body.String(), `"home"`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestLocalAdminUnavailable(t *testing.T) {
	h := localTestHandler(nil)
	r := localRequest(http.MethodGet, "/local/api/status", "")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, r)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d, want 503", rec.Code)
	}
}

func TestLocalHostAllowsListenHost(t *testing.T) {
	h := localTestHandler(&fakeLocalAdmin{})
	h.LocalListenAddr = "home.lan:7433"
	r := localRequest(http.MethodGet, "/local/api/status", "")
	r.Host = "home.lan:7433"
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body.String())
	}
}
