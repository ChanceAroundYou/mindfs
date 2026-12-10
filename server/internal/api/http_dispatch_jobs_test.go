package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"mindfs/internal/dispatch"
	"mindfs/server/internal/dispatchjob"
)

type apiFakeAdapter struct{}

func (apiFakeAdapter) Name() string { return "fake" }
func (apiFakeAdapter) Manifest() dispatch.Manifest {
	return dispatch.Manifest{Harness: "fake", Entries: map[string]dispatch.ManifestEntry{"fake-model": {ID: "fake-model"}}}
}
func (apiFakeAdapter) Preflight(context.Context, dispatch.Env, string, dispatch.AdapterOptions) (dispatch.PreflightInfo, error) {
	return dispatch.PreflightInfo{Version: "t", Binary: "/bin/fake", Agent: "fake"}, nil
}
func (apiFakeAdapter) Dispatch(_ context.Context, _ dispatch.Env, req dispatch.DispatchRequest) (dispatch.DispatchResult, error) {
	return dispatch.DispatchResult{SelectedModel: req.Model, ReplyText: req.Prompt}, nil
}

func dispatchTestHandler(enabled bool, token string) *HTTPHandler {
	return &HTTPHandler{
		DispatchRemoteEnabled: enabled,
		DispatchNodeToken:     token,
		DispatchJobs: dispatchjob.NewService(dispatchjob.Options{
			Registry: map[string]dispatch.Adapter{"fake": apiFakeAdapter{}},
		}),
	}
}

func submitRequest(remoteAddr string, body string, headers map[string]string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/dispatch/jobs", bytes.NewBufferString(body))
	req.RemoteAddr = remoteAddr
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

func TestDispatchEndpointDisabledIsNotFound(t *testing.T) {
	h := dispatchTestHandler(false, "")
	rec := httptest.NewRecorder()
	h.handleDispatchJobSubmit(rec, submitRequest("127.0.0.1:5000", `{}`, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestDispatchLoopbackWithoutTokenAllowed(t *testing.T) {
	h := dispatchTestHandler(true, "")
	rec := httptest.NewRecorder()
	h.handleDispatchJobSubmit(rec, submitRequest("127.0.0.1:5000", `{"harness":"fake","model":"fake-model","prompt":"x"}`, nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body %s)", rec.Code, rec.Body.String())
	}
}

func TestDispatchRelayedWithoutTokenRejected(t *testing.T) {
	h := dispatchTestHandler(true, "")
	rec := httptest.NewRecorder()
	h.handleDispatchJobSubmit(rec, submitRequest("127.0.0.1:5000", `{"harness":"fake","model":"fake-model","prompt":"x"}`,
		map[string]string{"X-MindFS-Relay-Edge": "edge-1"}))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestDispatchNonLoopbackWithoutTokenRejected(t *testing.T) {
	h := dispatchTestHandler(true, "")
	rec := httptest.NewRecorder()
	h.handleDispatchJobSubmit(rec, submitRequest("192.168.1.50:4000", `{"harness":"fake","model":"fake-model","prompt":"x"}`, nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestDispatchTokenMismatchRejected(t *testing.T) {
	h := dispatchTestHandler(true, "correct-token")
	rec := httptest.NewRecorder()
	h.handleDispatchJobSubmit(rec, submitRequest("192.168.1.50:4000", `{"harness":"fake","model":"fake-model","prompt":"x"}`,
		map[string]string{dispatchNodeTokenHeader: "wrong"}))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestDispatchTokenMatchAcceptedFromRemote(t *testing.T) {
	h := dispatchTestHandler(true, "correct-token")
	rec := httptest.NewRecorder()
	h.handleDispatchJobSubmit(rec, submitRequest("192.168.1.50:4000", `{"harness":"fake","model":"fake-model","prompt":"x"}`,
		map[string]string{dispatchNodeTokenHeader: "correct-token"}))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body %s)", rec.Code, rec.Body.String())
	}
}

func TestDispatchJobGetLifecycle(t *testing.T) {
	h := dispatchTestHandler(true, "")
	submit := httptest.NewRecorder()
	h.handleDispatchJobSubmit(submit, submitRequest("127.0.0.1:5000", `{"harness":"fake","model":"fake-model","prompt":"pong"}`, nil))
	if submit.Code != http.StatusAccepted {
		t.Fatalf("submit status = %d", submit.Code)
	}
	jobID := jobIDFrom(t, submit.Body.Bytes())

	req := httptest.NewRequest(http.MethodGet, "/api/dispatch/jobs/"+jobID+"?wait=5s", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	rec := httptest.NewRecorder()
	router := chi.NewRouter()
	router.Get("/api/dispatch/jobs/{job}", h.handleDispatchJobGet)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("get status = %d, want 200", rec.Code)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte(`"exit_code":0`)) {
		t.Fatalf("unexpected get body: %s", rec.Body.String())
	}
}

func TestDispatchJobGetUnknown(t *testing.T) {
	h := dispatchTestHandler(true, "")
	req := httptest.NewRequest(http.MethodGet, "/api/dispatch/jobs/missing", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	rec := httptest.NewRecorder()
	router := chi.NewRouter()
	router.Get("/api/dispatch/jobs/{job}", h.handleDispatchJobGet)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func jobIDFrom(t *testing.T, body []byte) string {
	t.Helper()
	idx := bytes.Index(body, []byte(`"job_id":"`))
	if idx < 0 {
		t.Fatalf("no job_id in %s", body)
	}
	rest := body[idx+len(`"job_id":"`):]
	end := bytes.IndexByte(rest, '"')
	if end < 0 {
		t.Fatalf("malformed job_id in %s", body)
	}
	return string(rest[:end])
}
func TestDispatchJobCancelEndpoint(t *testing.T) {
	h := dispatchTestHandler(true, "")
	rec := httptest.NewRecorder()
	h.handleDispatchJobSubmit(rec, submitRequest("127.0.0.1:5000", `{"harness":"fake","model":"fake-model","prompt":"x"}`, nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit status = %d", rec.Code)
	}
	jobID := jobIDFrom(t, rec.Body.Bytes())

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("job", jobID)
	cancelReq := httptest.NewRequest(http.MethodPost, "/api/dispatch/jobs/"+jobID+"/cancel", nil)
	cancelReq.RemoteAddr = "127.0.0.1:5000"
	cancelReq = cancelReq.WithContext(context.WithValue(cancelReq.Context(), chi.RouteCtxKey, rctx))
	cancelRec := httptest.NewRecorder()
	h.handleDispatchJobCancel(cancelRec, cancelReq)
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("cancel status = %d body=%s", cancelRec.Code, cancelRec.Body.String())
	}

	missingCtx := chi.NewRouteContext()
	missingCtx.URLParams.Add("job", "missing")
	missingReq := httptest.NewRequest(http.MethodPost, "/api/dispatch/jobs/missing/cancel", nil)
	missingReq.RemoteAddr = "127.0.0.1:5000"
	missingReq = missingReq.WithContext(context.WithValue(missingReq.Context(), chi.RouteCtxKey, missingCtx))
	missingRec := httptest.NewRecorder()
	h.handleDispatchJobCancel(missingRec, missingReq)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("missing cancel status = %d", missingRec.Code)
	}
}
