package controlsync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"mindfs/server/internal/kanban"
)

const workflowRelayTestToken = "relay-test-token"

// newWorkflowRelayTestServer 校验签名（覆盖规范化查询串）与 body hash，
// 模拟主控 /api/control-sync/workflows/* 的验签顺序。
func newWorkflowRelayTestServer(t *testing.T, path string, respond func(w http.ResponseWriter, r *http.Request, body []byte)) *httptest.Server {
	t.Helper()
	nonces := NewNonceCache(time.Minute)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			t.Errorf("path = %q, want %q", r.URL.Path, path)
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		q.Del("_")
		if err := VerifySyncRequest(r, []byte(q.Encode()), SyncVerifyOptions{Token: workflowRelayTestToken, Nonces: nonces}); err != nil {
			t.Errorf("VerifySyncRequest: %v", err)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if got := q.Get("role"); got != "worker" {
			t.Errorf("role = %q, want worker", got)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if len(body) > 0 {
			sum := sha256.Sum256(body)
			if q.Get("body_sha256") != hex.EncodeToString(sum[:]) {
				t.Errorf("body_sha256 mismatch")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		respond(w, r, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newTestWorkflowRelayClient(t *testing.T, srv *httptest.Server) *WorkflowRelayClient {
	t.Helper()
	c, err := NewWorkflowRelayClient(WorkflowRelayOptions{
		PrimaryURL: srv.URL,
		Token:      workflowRelayTestToken,
		InstanceID: "wsl-1",
		Client:     srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewWorkflowRelayClient: %v", err)
	}
	return c
}

func TestWorkflowRelayClientPublishSignsBodyHash(t *testing.T) {
	want := kanban.WorkflowVersion{Version: "wf:v1", WorkflowID: "wf", PublishedBy: "node:wsl-1"}
	srv := newWorkflowRelayTestServer(t, "/api/control-sync/workflows/publish", func(w http.ResponseWriter, _ *http.Request, body []byte) {
		var req WorkflowPublishRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("decode publish body: %v", err)
		}
		if req.WorkflowID != "wf" || req.RequestID != "req-1" {
			t.Errorf("publish request = %+v", req)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"version": want})
	})
	c := newTestWorkflowRelayClient(t, srv)
	got, err := c.Publish(context.Background(), WorkflowPublishRequest{
		WorkflowID: "wf", Name: "n", RequestID: "req-1",
		Graph: kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{ID: "a", Name: "a", Kind: kanban.NodeKindAgent, Params: map[string]any{}}}},
	})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if got.Version != want.Version {
		t.Fatalf("version = %q, want %q", got.Version, want.Version)
	}
}

func TestWorkflowRelayClientDeleteSignsBodyHash(t *testing.T) {
	called := false
	srv := newWorkflowRelayTestServer(t, "/api/control-sync/workflows/delete", func(w http.ResponseWriter, _ *http.Request, body []byte) {
		called = true
		var req WorkflowDeleteRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("decode delete body: %v", err)
		}
		if req.WorkflowID != "wf" || req.Confirm != "wf" || req.LatestVersion != "wf:v1" {
			t.Errorf("delete request = %+v", req)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"deleted":"wf"}`))
	})
	c := newTestWorkflowRelayClient(t, srv)
	if err := c.Delete(context.Background(), WorkflowDeleteRequest{WorkflowID: "wf", LatestVersion: "wf:v1", Confirm: "wf"}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if !called {
		t.Fatal("delete endpoint not called")
	}
}

func TestWorkflowRelayClientCatalog(t *testing.T) {
	srv := newWorkflowRelayTestServer(t, "/api/control-sync/workflows/catalog", func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"metas":[{"id":"wf"}],"drafts":[],"versions":[{"version":"wf:v1","workflow_id":"wf"}],"deleted":[{"id":"wf-gone","latest_version":"wf-gone:v1"}]}`))
	})
	c := newTestWorkflowRelayClient(t, srv)
	cat, err := c.Catalog(context.Background())
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if len(cat.Metas) != 1 || cat.Metas[0].ID != "wf" {
		t.Fatalf("metas = %+v", cat.Metas)
	}
	if len(cat.Versions) != 1 || cat.Versions[0].Version != "wf:v1" {
		t.Fatalf("versions = %+v", cat.Versions)
	}
	remote, err := c.PullWorkflowCatalog(context.Background())
	if err != nil {
		t.Fatalf("PullWorkflowCatalog: %v", err)
	}
	if len(remote.Metas) != 1 || remote.Metas[0].ID != "wf" {
		t.Fatalf("remote metas = %+v", remote.Metas)
	}
	if len(remote.Versions) != 1 || remote.Versions[0].Version != "wf:v1" {
		t.Fatalf("remote versions = %+v", remote.Versions)
	}
	// 墓碑必须通过拉取端口透传，否则 worker 拉不到删除证据。
	if len(remote.Deleted) != 1 || remote.Deleted[0].ID != "wf-gone" || remote.Deleted[0].LatestVersion != "wf-gone:v1" {
		t.Fatalf("remote deleted = %+v", remote.Deleted)
	}
}
