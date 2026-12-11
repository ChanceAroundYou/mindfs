package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"mindfs/server/internal/kanban"
)

func seedRemoteVersion(t *testing.T, store *kanban.WorkflowStore, id, requestID, publishedBy string) kanban.WorkflowVersion {
	t.Helper()
	v, err := store.AppendPublishedVersion(context.Background(), kanban.WorkflowVersionAppend{
		WorkflowID: id,
		Name:       id,
		Graph: kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{
			ID: "a", Name: "a", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "seed"},
		}}},
		RequestID: requestID,
	}, publishedBy)
	if err != nil {
		t.Fatalf("seed version: %v", err)
	}
	return v
}

func deleteBody(workflowID, latestVersion, confirm string) []byte {
	b, _ := json.Marshal(map[string]string{
		"workflow_id":    workflowID,
		"latest_version": latestVersion,
		"confirm":        confirm,
	})
	return b
}

func doRelayDelete(t *testing.T, h *HTTPHandler, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := signedRelayWorkflowRequest(t, http.MethodPost, "/api/control-sync/workflows/delete", relayWorkerToken, "wsl-1", body, body)
	rec := httptest.NewRecorder()
	h.handleControlSyncWorkflowDelete(rec, req)
	return rec
}

func TestWorkflowRelayDeleteRequiresConfirmation(t *testing.T) {
	h, store := workflowRelayHandler(t)
	seedRemoteVersion(t, store, "wf-del", "req-del", "node:wsl-1")

	rec := doRelayDelete(t, h, deleteBody("wf-del", "wf-del:v1", "not-the-id"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing confirmation = %d, want 400 body=%s", rec.Code, rec.Body.String())
	}
	if deleted, _ := store.ListDeleted(context.Background()); len(deleted) != 0 {
		t.Fatalf("bad confirmation wrote tombstone: %+v", deleted)
	}
}

func TestWorkflowRelayDeleteRejectsForeignNode(t *testing.T) {
	h, store := workflowRelayHandler(t)
	seedRemoteVersion(t, store, "wf-owned", "req-owned", "node:wsl-1")

	rec := doRelayDelete(t, h, deleteBody("wf-owned", "wf-owned:v1", "wf-owned"))
	// 请求来自 wsl-1；版本属于 node:wsl -> 检查通过。改用 fn-1 重发以测非发布节点。
	if rec.Code != http.StatusOK {
		t.Fatalf("owner delete = %d body=%s", rec.Code, rec.Body.String())
	}
	seedRemoteVersion(t, store, "wf-other", "req-other", "node:wsl-1")
	foreign := signedRelayWorkflowRequest(t, http.MethodPost, "/api/control-sync/workflows/delete", "fn-secret", "fn-1",
		deleteBody("wf-other", "wf-other:v1", "wf-other"), deleteBody("wf-other", "wf-other:v1", "wf-other"))
	foreignRec := httptest.NewRecorder()
	h.handleControlSyncWorkflowDelete(foreignRec, foreign)
	if foreignRec.Code != http.StatusForbidden {
		t.Fatalf("foreign delete = %d, want 403 body=%s", foreignRec.Code, foreignRec.Body.String())
	}
}

func TestWorkflowRelayDeleteTombstonesAndRepublishAdvances(t *testing.T) {
	ctx := context.Background()
	h, store := workflowRelayHandler(t)
	seedRemoteVersion(t, store, "wf-del", "req-del", "node:wsl-1")

	rec := doRelayDelete(t, h, deleteBody("wf-del", "wf-del:v1", "wf-del"))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d body=%s", rec.Code, rec.Body.String())
	}
	deleted, err := store.ListDeleted(ctx)
	if err != nil {
		t.Fatalf("ListDeleted: %v", err)
	}
	if len(deleted) != 1 || deleted[0].DeletedBy != "node:wsl-1" || deleted[0].Instance != "wsl-1" {
		t.Fatalf("tombstone = %+v", deleted)
	}
	if versions, _ := store.ListVersions(ctx); len(versions) != 0 {
		t.Fatalf("versions after delete: %+v", versions)
	}
	// 再次发布得到 :v2，序号不复用。
	next, err := store.AppendPublishedVersion(ctx, kanban.WorkflowVersionAppend{
		WorkflowID: "wf-del", Name: "again", RequestID: "req-again",
		Graph: kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{ID: "b", Name: "b", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "seed"}}}},
	}, "node:wsl-1")
	if err != nil {
		t.Fatalf("republish: %v", err)
	}
	if next.Version != "wf-del:v2" {
		t.Fatalf("republish version = %q, want wf-del:v2", next.Version)
	}
}

// Only the publisher of the *current* latest version may delete. A node that
// published an older version must not be able to tombstone a workflow a newer
// node has taken over just by naming its own stale version in latest_version.
func TestWorkflowRelayDeleteRejectsStaleLatestVersion(t *testing.T) {
	ctx := context.Background()
	h, store := workflowRelayHandler(t)
	seedRemoteVersion(t, store, "wf-shared", "req-v1", "node:wsl-1")
	seedRemoteVersion(t, store, "wf-shared", "req-v2", "node:fn-1")

	rec := doRelayDelete(t, h, deleteBody("wf-shared", "wf-shared:v1", "wf-shared"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("stale-version delete = %d, want 403 body=%s", rec.Code, rec.Body.String())
	}
	if _, err := store.GetVersion(ctx, "wf-shared:v2"); err != nil {
		t.Fatalf("stale delete removed the newer version: %v", err)
	}
}
