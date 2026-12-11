package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
)

type fakeRelayToken struct {
	token string
	role  string
}

// fakeRelayTokens 按 instanceID 校验 token，模拟主控的 relay 凭据表。
type fakeRelayTokens map[string]fakeRelayToken

func (f fakeRelayTokens) VerifyRelayToken(_ context.Context, instanceID, token string, _ time.Time) (controlsync.RelayToken, error) {
	rec, ok := f[instanceID]
	if !ok || rec.token != token {
		return controlsync.RelayToken{}, controlsync.ErrRelayTokenNotFound
	}
	return controlsync.RelayToken{InstanceID: instanceID, Role: rec.role, Name: instanceID}, nil
}

const relayWorkerToken = "worker-secret"

func workflowRelayHandler(t *testing.T) (*HTTPHandler, *kanban.WorkflowStore) {
	t.Helper()
	store := kanban.NewWorkflowStore(t.TempDir())
	tokens := fakeRelayTokens{
		"wsl-1":  {token: relayWorkerToken, role: "worker"},
		"fn-1":   {token: "fn-secret", role: "worker"},
		"edge-1": {token: "edge-secret", role: "edge"},
	}
	h := &HTTPHandler{
		AppContext:       &AppContext{Kanban: &kanban.Service{Workflows: store}},
		NodeRole:         nodeinfo.RoleController,
		ControlSyncToken: "legacy-edge-token",
		RelayTokens:      tokens,
	}
	return h, store
}

// signedRelayWorkflowRequest 按 relay 隧道约定签名：签名覆盖规范化查询串，
// POST body 必须把 body_sha256 放进查询串。hashBody 允许与 body 不同以测篡改。
func signedRelayWorkflowRequest(t *testing.T, method, path, token, instance string, body, hashBody []byte) *http.Request {
	t.Helper()
	u, err := url.Parse(path)
	if err != nil {
		t.Fatalf("parse path: %v", err)
	}
	q := u.Query()
	q.Set("role", "worker")
	if body != nil {
		sum := sha256.Sum256(hashBody)
		q.Set("body_sha256", hex.EncodeToString(sum[:]))
	}
	u.RawQuery = q.Encode()
	req := httptest.NewRequest(method, u.String(), bytes.NewReader(body))
	req.Header.Set(controlsync.SyncInstanceHeader, instance)
	if err := controlsync.SignSyncRequest(req, token, instance, []byte(q.Encode()), time.Now()); err != nil {
		t.Fatalf("sign: %v", err)
	}
	return req
}

func publishBody(workflowID, requestID string) []byte {
	return []byte(`{"workflow_id":"` + workflowID + `","name":"远端流程","description":"","root_id":"","graph":` + wfGraphJSON + `,"request_id":"` + requestID + `"}`)
}

func TestWorkflowRelayPublishRejectsBadAuthAndRole(t *testing.T) {
	h, _ := workflowRelayHandler(t)
	body := publishBody("wf-relay", "req-1")

	// 没有签名头。
	unsigned := httptest.NewRequest(http.MethodPost, "/api/control-sync/workflows/publish?role=worker", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.handleControlSyncWorkflowPublish(rec, unsigned)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned = %d, want 401", rec.Code)
	}

	// edge 角色凭据能过签名，但发布接口只认 worker。
	req := signedRelayWorkflowRequest(t, http.MethodPost, "/api/control-sync/workflows/publish", "edge-secret", "edge-1", body, body)
	rec = httptest.NewRecorder()
	h.handleControlSyncWorkflowPublish(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("edge role = %d, want 401", rec.Code)
	}
}

func TestWorkflowRelayPublishAppendsAndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	h, store := workflowRelayHandler(t)
	body := publishBody("wf-relay", "req-1")

	for i := 0; i < 2; i++ {
		req := signedRelayWorkflowRequest(t, http.MethodPost, "/api/control-sync/workflows/publish", relayWorkerToken, "wsl-1", body, body)
		rec := httptest.NewRecorder()
		h.handleControlSyncWorkflowPublish(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("publish #%d = %d body=%s", i+1, rec.Code, rec.Body.String())
		}
		var resp struct {
			Version kanban.WorkflowVersion `json:"version"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Version.Version != "wf-relay:v1" {
			t.Fatalf("publish #%d version = %q, want wf-relay:v1", i+1, resp.Version.Version)
		}
		if resp.Version.PublishedBy != "node:wsl-1" {
			t.Fatalf("published_by = %q, want node:wsl-1", resp.Version.PublishedBy)
		}
	}
	versions, err := store.ListVersions(ctx)
	if err != nil {
		t.Fatalf("ListVersions: %v", err)
	}
	if len(versions) != 1 {
		t.Fatalf("replay appended a second version: %+v", versions)
	}
}

func TestWorkflowRelayPublishRejectsTamperedBody(t *testing.T) {
	h, store := workflowRelayHandler(t)
	body := publishBody("wf-tamper", "req-1")
	tampered := publishBody("wf-tamper", "req-evil")
	req := signedRelayWorkflowRequest(t, http.MethodPost, "/api/control-sync/workflows/publish", relayWorkerToken, "wsl-1", tampered, body)
	rec := httptest.NewRecorder()
	h.handleControlSyncWorkflowPublish(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("tampered body = %d, want 401", rec.Code)
	}
	if versions, _ := store.ListVersions(context.Background()); len(versions) != 0 {
		t.Fatalf("tampered publish wrote versions: %+v", versions)
	}
}

func TestWorkflowRelayCatalogOmitsTombstones(t *testing.T) {
	ctx := context.Background()
	h, store := workflowRelayHandler(t)
	if _, err := store.AppendPublishedVersion(ctx, kanban.WorkflowVersionAppend{
		WorkflowID: "wf-live", Name: "live", Graph: kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{ID: "a", Name: "a", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "seed"}}}},
		RequestID: "req-live",
	}, "node:wsl-1"); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := store.DeleteWorkflow(ctx, "wf-live"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	req := signedRelayWorkflowRequest(t, http.MethodGet, "/api/control-sync/workflows/catalog", relayWorkerToken, "wsl-1", nil, nil)
	rec := httptest.NewRecorder()
	h.handleControlSyncWorkflowCatalog(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("catalog = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Metas   []kanban.WorkflowMeta      `json:"metas"`
		Deleted []kanban.WorkflowTombstone `json:"deleted"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, m := range resp.Metas {
		if m.ID == "wf-live" {
			t.Fatalf("catalog leaked tombstoned workflow: %+v", m)
		}
	}
	// 墓碑必须随目录下发给 worker：否则 worker 镜像与存量缓存永远保留已删除项。
	found := false
	for _, tomb := range resp.Deleted {
		if tomb.ID == "wf-live" && tomb.LatestVersion == "wf-live:v1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("catalog missing tombstone for wf-live: %s", rec.Body.String())
	}
}
