package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestWorkflowDraftCreateRejectsUnknownNodeFields(t *testing.T) {
	h, _, _ := workflowsHandler(t)
	body := `{"workflow_id":"strict-wf","graph":{"nodes":[{"id":"a","kind":"agent","agent":"claude","params":{"prompt":"do it"}}]}}`
	rec := doReq(t, h, http.MethodPost, "/api/workflows", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); !strings.Contains(got, "unknown field") || !strings.Contains(got, "agent") {
		t.Fatalf("body=%s, want unknown field name", got)
	}
}

func TestWorkflowDraftUpdateRejectsUnknownFields(t *testing.T) {
	h, _, _ := workflowsHandler(t)
	if rec := doReq(t, h, http.MethodPost, "/api/workflows", `{"workflow_id":"strict-upd","graph":`+wfGraphJSON+`}`); rec.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := `{"base_revision":"r1","graph":{"nodes":[{"id":"a","kind":"agent","prompt":"top-level","params":{"prompt":"do it"}}]}}`
	rec := doReq(t, h, http.MethodPut, "/api/workflows/strict-upd", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); !strings.Contains(got, "unknown field") {
		t.Fatalf("body=%s, want unknown field error", got)
	}
}
