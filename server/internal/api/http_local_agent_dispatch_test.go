package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"mindfs/internal/dispatch"
	"mindfs/server/internal/dispatchjob"
)

type dispatchTestAdapter struct{}

func (dispatchTestAdapter) Name() string { return "fake" }

func (dispatchTestAdapter) Manifest() dispatch.Manifest {
	return dispatch.Manifest{Harness: "fake", Entries: map[string]dispatch.ManifestEntry{"fake-model": {ID: "fake-model"}}}
}

func (dispatchTestAdapter) Preflight(context.Context, string, dispatch.AdapterOptions) (dispatch.PreflightInfo, error) {
	return dispatch.PreflightInfo{Version: "test", Binary: "/bin/fake", Agent: "fake"}, nil
}

func (dispatchTestAdapter) Dispatch(_ context.Context, req dispatch.DispatchRequest) (dispatch.DispatchResult, error) {
	return dispatch.DispatchResult{SelectedModel: req.Model, ReplyText: req.Prompt}, nil
}

func newDispatchTestHandler(t *testing.T) *HTTPHandler {
	t.Helper()
	svc := dispatchjob.NewService(dispatchjob.Options{
		Registry: map[string]dispatch.Adapter{"fake": dispatchTestAdapter{}},
	})
	return &HTTPHandler{NodeName: "home", LocalCLIToken: "local-secret", DispatchJobs: svc}
}

// TestLocalDispatchSubmitReturnsImmediatelyThenPolls covers the async seam: the
// POST returns 202 with a running job id without waiting for the harness, and a
// subsequent GET poll drives the job to its completed receipt.
func TestLocalDispatchSubmitReturnsImmediatelyThenPolls(t *testing.T) {
	h := newDispatchTestHandler(t)

	req := httptest.NewRequest(http.MethodPost, "/local/api/agent/dispatch?node=local",
		strings.NewReader(`{"harness":"fake","model":"fake-model","prompt":"hello"}`))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:7331"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(localHeaderName, localHeaderValue)
	req.Header.Set(localCLIHeaderName, "local-secret")
	rec := httptest.NewRecorder()
	h.handleLocalAgentDispatch(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var sub map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &sub); err != nil {
		t.Fatalf("decode submit: %v", err)
	}
	if sub["status"] != "running" {
		t.Fatalf("submit status = %v, want running", sub["status"])
	}
	id, _ := sub["job_id"].(string)
	if strings.TrimSpace(id) == "" {
		t.Fatalf("submit returned no job id: %+v", sub)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		preq := httptest.NewRequest(http.MethodGet,
			"/local/api/agent/dispatch?node=local&job="+url.QueryEscape(id)+"&wait=50ms", nil)
		preq.RemoteAddr = "127.0.0.1:54321"
		preq.Host = "127.0.0.1:7331"
		preq.Header.Set(localCLIHeaderName, "local-secret")
		prec := httptest.NewRecorder()
		h.handleLocalAgentDispatchPoll(prec, preq)

		if prec.Code != http.StatusOK {
			t.Fatalf("poll status = %d, body = %s", prec.Code, prec.Body.String())
		}
		var view map[string]any
		if err := json.Unmarshal(prec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode poll: %v", err)
		}
		if view["status"] != "running" {
			if view["status"] != "ok" {
				t.Fatalf("terminal status = %v (%v), want ok", view["status"], view["error"])
			}
			if ec, _ := view["exit_code"].(float64); int(ec) != dispatch.ExitOK {
				t.Fatalf("exit = %v, want %d", view["exit_code"], dispatch.ExitOK)
			}
			if view["job_id"] != id {
				t.Fatalf("job_id = %v, want %s", view["job_id"], id)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("dispatch did not complete within deadline")
		}
	}
}

// TestLocalDispatchPollRequiresJob guards the poll route against a missing job
// id so a malformed CLI request fails fast instead of long-polling nothing.
func TestLocalDispatchPollRequiresJob(t *testing.T) {
	h := newDispatchTestHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/local/api/agent/dispatch?node=local", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:7331"
	req.Header.Set(localCLIHeaderName, "local-secret")
	rec := httptest.NewRecorder()
	h.handleLocalAgentDispatchPoll(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}
