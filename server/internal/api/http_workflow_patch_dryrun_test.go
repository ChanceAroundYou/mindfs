package api

import (
	"net/http"
	"testing"
)

// Subset review happens before apply: the draft validate endpoint must return
// the same static dry-run a full proposal gets, so the UI can re-check exactly
// the operations the user accepted without computing a second graph
// client-side. Runflow has no validate stage — its only edit path is
// PUT /api/tasks/{id}/runflow, which validates then saves atomically.
func TestWorkflowPatchValidateReturnsServerDryRun(t *testing.T) {
	h, _, _ := workflowsHandler(t)
	if rec := doReq(t, h, http.MethodPost, "/api/workflows", `{"workflow_id":"dryrun-wf","author":"agent","graph":`+wfGraphJSON+`}`); rec.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}
	patch := `{"base_revision":"r1","operations":[{"id":"op-add","op":"add_node","node":{"id":"b","kind":"notify","params":{"message":"done"}}},{"id":"op-edge","op":"add_edge","edge":{"from":"a","to":"b"}}]}`
	rec := doReq(t, h, http.MethodPost, "/api/workflows/dryrun-wf/patch/validate", patch)
	if rec.Code != http.StatusOK {
		t.Fatalf("draft validate status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeBody(t, rec)
	if _, ok := body["diff"].(map[string]any); !ok {
		t.Fatalf("draft validate lost diff: %s", rec.Body.String())
	}
	dry, ok := body["dry_run"].(map[string]any)
	if !ok {
		t.Fatalf("draft validate missing dry_run: %s", rec.Body.String())
	}
	if dry["status"] == nil || dry["status"] == "" {
		t.Fatalf("draft dry_run status missing: %s", rec.Body.String())
	}
	if _, ok := dry["steps"].([]any); !ok {
		t.Fatalf("draft dry_run steps missing: %s", rec.Body.String())
	}
	if rec := doReq(t, h, http.MethodGet, "/api/workflows/dryrun-wf/snapshot", ""); decodeBody(t, rec)["draft"].(map[string]any)["revision"] != "r1" {
		t.Fatal("validate advanced the draft revision")
	}
}
