package api

import (
	"context"
	"net/http"
	"testing"

	"mindfs/server/internal/nodeinfo"
)

// Agent patch authoring on a worker must read/write workflows.local.json, never the
// control-plane workflows.json. The allowlist in isWorkerLocalWorkflowPath lets
// patch/validate and patch/apply through on workers, so these handlers must target
// the authoring store.

func TestWorkerWorkflowPatchValidateReadsLocalDraft(t *testing.T) {
	h, svc, _ := workflowStoresHandler(t, nodeinfo.RoleWorker)
	seedWorkflowDraft(t, svc.LocalWorkflows, "worker-wf")
	// Empty operations yields 422 once the draft is found. A 404 means the handler
	// looked in the control store and never saw the local draft.
	rec := doReq(t, h, http.MethodPost, "/api/workflows/worker-wf/patch/validate", `{"base_revision":"r1","operations":[]}`)
	if rec.Code == http.StatusNotFound {
		t.Fatalf("validate read the wrong store; local draft reported missing: %s", rec.Body.String())
	}
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("validate status=%d, want 422 body=%s", rec.Code, rec.Body.String())
	}
}

func TestWorkerWorkflowPatchApplyWritesLocalDraft(t *testing.T) {
	ctx := context.Background()
	h, svc, _ := workflowStoresHandler(t, nodeinfo.RoleWorker)
	seedWorkflowDraft(t, svc.LocalWorkflows, "worker-wf")
	seedWorkflowDraft(t, svc.Workflows, "worker-wf")
	controlBefore := workflowFileBytes(t, svc.Workflows.Path())

	patch := `{"base_revision":"r1","author":"agent","operations":[
		{"id":"op-add","op":"add_node","node":{"id":"b","kind":"notify","params":{"message":"done"}}},
		{"id":"op-edge","op":"add_edge","edge":{"from":"seed","to":"b"}}]}`
	rec := doReq(t, h, http.MethodPost, "/api/workflows/worker-wf/patch/apply", patch)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status=%d, want 200 body=%s", rec.Code, rec.Body.String())
	}
	local, err := svc.LocalWorkflows.GetDraft(ctx, "worker-wf")
	if err != nil {
		t.Fatalf("local draft missing after apply: %v", err)
	}
	if local.Revision != "r2" {
		t.Fatalf("local draft revision = %q, want r2", local.Revision)
	}
	if got := workflowFileBytes(t, svc.Workflows.Path()); got != controlBefore {
		t.Fatalf("worker patch/apply wrote the control store:\nbefore=%s\nafter=%s", controlBefore, got)
	}
}
