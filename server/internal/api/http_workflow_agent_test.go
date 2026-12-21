package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/server/internal/kanban"
)

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode body: %v (%s)", err, rec.Body.String())
	}
	return out
}

func TestWorkflowDraftAgentSnapshotPatchAndProposal(t *testing.T) {
	h, svc, _ := workflowsHandler(t)
	if rec := doReq(t, h, http.MethodPost, "/api/workflows", `{"workflow_id":"agent-wf","author":"agent","graph":`+wfGraphJSON+`}`); rec.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec := doReq(t, h, http.MethodGet, "/api/workflows/agent-wf/snapshot", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("snapshot status=%d body=%s", rec.Code, rec.Body.String())
	}
	snap := decodeBody(t, rec)
	draft := snap["draft"].(map[string]any)
	if draft["revision"] != "r1" {
		t.Fatalf("snapshot revision = %v, want r1", draft["revision"])
	}

	bad := `{"base_revision":"r1","operations":[{"id":"op-bad","op":"add_node","node":{"id":"b","kind":"bogus"}}]}`
	rec = doReq(t, h, http.MethodPost, "/api/workflows/agent-wf/patch/validate", bad)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid validate status=%d body=%s", rec.Code, rec.Body.String())
	}
	issues := decodeBody(t, rec)["issues"].([]any)
	first, _ := issues[0].(map[string]any)
	if first["operation_id"] != "op-bad" || first["field"] != "node.kind" {
		t.Fatalf("issue = %+v, want op-bad/node.kind", first)
	}
	rec = doReq(t, h, http.MethodGet, "/api/workflows/agent-wf/snapshot", "")
	if rev := decodeBody(t, rec)["draft"].(map[string]any)["revision"]; rev != "r1" {
		t.Fatalf("validation advanced draft to %v", rev)
	}

	valid := `{"base_revision":"r1","author":"agent","operations":[
		{"id":"op-add","op":"add_node","node":{"id":"b","kind":"notify","params":{"message":"done"}}},
		{"id":"op-edge","op":"add_edge","edge":{"from":"a","to":"b"}}]}`
	rec = doReq(t, h, http.MethodPost, "/api/workflows/agent-wf/patch/apply", valid)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeBody(t, rec)
	if body["draft"].(map[string]any)["revision"] != "r2" {
		t.Fatalf("apply did not advance draft: %v", body["draft"])
	}
	if len(body["diff"].(map[string]any)["operations"].([]any)) != 2 {
		t.Fatalf("diff = %+v", body["diff"])
	}

	// Re-applying the same base is a CAS conflict. The payload must name the
	// authoritative revision so the client can adopt it instead of guessing.
	rec = doReq(t, h, http.MethodPost, "/api/workflows/agent-wf/patch/apply", valid)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale draft apply status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeBody(t, rec)["current_revision"]; got != "r2" {
		t.Fatalf("stale draft apply current_revision = %v, want r2 (%s)", got, rec.Body.String())
	}

	// 发布审批清理：publish-proposals 的创建/确认端点已移除；历史读取
	// （GET 列表）保持兼容。
	rec = doReq(t, h, http.MethodPost, "/api/workflows/agent-wf/publish-proposals", `{"revision":"r2","proposer":"agent"}`)
	if rec.Code == http.StatusOK {
		t.Fatalf("proposal create endpoint still live: status=%d body=%s", rec.Code, rec.Body.String())
	}
	// 历史 proposal 仍可读：经 store 种一条，再走 GET 列表。
	proposal, perr := svc.Workflows.ProposeWorkflowPublish(context.Background(), "agent-wf", "r2", "agent")
	if perr != nil {
		t.Fatalf("seed historical proposal: %v", perr)
	}
	rec = doReq(t, h, http.MethodGet, "/api/workflows/agent-wf/publish-proposals", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("proposal list status=%d body=%s", rec.Code, rec.Body.String())
	}
	items := decodeBody(t, rec)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != proposal.ID {
		t.Fatalf("historical proposal list = %+v", items)
	}
	rec = doReq(t, h, http.MethodPost, "/api/workflows/publish-proposals/"+proposal.ID+"/confirm", `{"published_by":"user"}`)
	if rec.Code == http.StatusOK {
		t.Fatalf("proposal confirm endpoint still live: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := svc.Workflows.GetVersion(context.Background(), "agent-wf:v2"); err == nil {
		t.Fatal("removed confirm endpoint still published a version")
	}
	rec = doReq(t, h, http.MethodGet, "/api/workflows/missing/publish-proposals", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing workflow proposal list status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestWorkflowDryRunInvalidGraphIsRejectedWithoutStore(t *testing.T) {
	h, _, _ := workflowsHandler(t)
	rec := doReq(t, h, http.MethodPost, "/api/workflows/dry-run", `{"graph":{"nodes":[{"id":"a","kind":"condition","params":{"routes":["pass","fail"]}}]}}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid dry-run status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestWorkflowAgentNotFoundStatuses(t *testing.T) {
	h, _, _ := workflowsHandler(t)
	rec := doReq(t, h, http.MethodPost, "/api/workflows/missing/patch/apply", `{"base_revision":"r1","operations":[{"id":"op","op":"add_node","node":{"id":"b","kind":"notify"}}]}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing draft apply status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doReq(t, h, http.MethodPost, "/api/workflows/publish-proposals/prop-missing/confirm", `{"published_by":"user"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing proposal status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestWorkflowAgentPatchPayloadAndOperationLimits(t *testing.T) {
	h, _, _ := workflowsHandler(t)
	doReq(t, h, http.MethodPost, "/api/workflows", `{"workflow_id":"limit-wf","graph":`+wfGraphJSON+`}`)
	ops := make([]map[string]any, 0, kanban.WorkflowPatchMaxOperations+1)
	for i := 0; i <= kanban.WorkflowPatchMaxOperations; i++ {
		ops = append(ops, map[string]any{"id": "op", "op": "add_node", "node": map[string]any{"id": "n", "kind": "notify"}})
	}
	b, _ := json.Marshal(map[string]any{"base_revision": "r1", "operations": ops})
	rec := doReq(t, h, http.MethodPost, "/api/workflows/limit-wf/patch/validate", string(b))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("too many operations status=%d body=%s", rec.Code, rec.Body.String())
	}

	padding := strings.Repeat("x", workflowAgentBodyLimit)
	oversized := `{"base_revision":"r1","author":"` + padding + `","operations":[]}`
	rec = doReq(t, h, http.MethodPost, "/api/workflows/limit-wf/patch/validate", oversized)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized payload status=%d body=%s", rec.Code, rec.Body.String())
	}
	// A complete JSON document followed by trailing whitespace is valid for a
	// streaming decoder; the size cap must still reject it.
	trailing := `{"base_revision":"r1","operations":[]}` + strings.Repeat(" ", workflowAgentBodyLimit)
	rec = doReq(t, h, http.MethodPost, "/api/workflows/limit-wf/patch/validate", trailing)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("trailing oversized payload status=%d body=%s", rec.Code, rec.Body.String())
	}
}

