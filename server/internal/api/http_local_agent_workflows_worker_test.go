package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"

	"github.com/go-chi/chi/v5"
)

type workerGatewayFixture struct {
	handler *HTTPHandler
	router  http.Handler
	svc     *kanban.Service
	root    fs.RootInfo
	relay   *fakeWorkflowRelay
	chatTok string
}

func newWorkerGatewayFixture(t *testing.T) *workerGatewayFixture {
	t.Helper()
	root := fs.NewRootInfo("wind-diff-world-model", "wind-diff-world-model", t.TempDir())
	svc := kanban.NewService(singleRootProviderT{root: root})
	dir := t.TempDir()
	svc.Workflows = kanban.NewWorkflowStore(dir)
	svc.LocalWorkflows = kanban.NewWorkflowStoreFile(dir, "workflows.local.json")
	svc.MirrorWorkflows = kanban.NewWorkflowStoreFile(dir, "workflows.mirror.json")
	relay := &fakeWorkflowRelay{}
	reg := agentgw.NewCallerRegistry()
	h := &HTTPHandler{
		AppContext:      &AppContext{Kanban: svc, WorkflowRelay: relay},
		LocalCLIToken:   "cli-secret",
		LocalListenAddr: "127.0.0.1:7433",
		NodeName:        "pc-wsl",
		NodeID:          "pc-wsl",
		NodeRole:        nodeinfo.RoleWorker,
		CallerRegistry:  reg,
		// AgentRouter stays nil on purpose: any forwarded control-plane call would
		// answer 503, so a 200 proves the gateway replayed locally.
	}
	r := chi.NewRouter()
	h.registerLocalRoutes(r)
	return &workerGatewayFixture{
		handler: h, router: r, svc: svc, root: root, relay: relay,
		chatTok: reg.Issue(agentgw.CallerIdentity{
			UserID: "u1", NodeName: "pc-wsl", RootID: root.ID, SessionKey: "sess-c", Role: agentgw.RoleChat,
		}),
	}
}

func (f *workerGatewayFixture) do(t *testing.T, method, target, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:50000"
	req.Host = "127.0.0.1:7433"
	req.Header.Set(localCLIHeaderName, "cli-secret")
	req.Header.Set(localHeaderName, localHeaderValue)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set(callerTokenHeaderName, token)
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func seedScopedDraft(t *testing.T, store *kanban.WorkflowStore, id, rootID string) kanban.WorkflowDraft {
	t.Helper()
	graph := kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{
		ID: "seed", Name: "seed", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "seed"},
	}}}
	d, err := store.CreateDraft(context.Background(), id, rootID, "seed", graph)
	if err != nil {
		t.Fatalf("seed draft %s: %v", id, err)
	}
	return d
}

// 工单：worker 上的 CLI 建 workflow 必须落在本机 workflows.local.json，
// 而不是被网关转发到主控。
func TestWorkerGatewayCreatesDraftLocally(t *testing.T) {
	f := newWorkerGatewayFixture(t)
	body := `{"workflow_id":"wf-local","root_id":"` + f.root.ID + `","author":"agent","graph":` + wfGraphJSON + `}`
	rec := f.do(t, http.MethodPost, "/local/api/agent/workflows", f.chatTok, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	d, err := f.svc.LocalWorkflows.GetDraft(context.Background(), "wf-local")
	if err != nil {
		t.Fatalf("draft must land in the worker-local store: %v", err)
	}
	if d.Graph.RootID != f.root.ID {
		t.Fatalf("draft root = %q, want %q", d.Graph.RootID, f.root.ID)
	}
	if _, err := f.svc.Workflows.GetDraft(context.Background(), "wf-local"); err == nil {
		t.Fatal("worker draft must not be written to the control-plane store")
	}
}

// 调用方处在项目里时，create 省略 root_id 也必须落成项目草稿，避免被当成 global。
func TestWorkerGatewayDefaultsDraftRootToCallerProject(t *testing.T) {
	f := newWorkerGatewayFixture(t)
	body := `{"workflow_id":"wf-default","author":"agent","graph":` + wfGraphJSON + `}`
	rec := f.do(t, http.MethodPost, "/local/api/agent/workflows", f.chatTok, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	d, err := f.svc.LocalWorkflows.GetDraft(context.Background(), "wf-default")
	if err != nil {
		t.Fatalf("draft missing: %v", err)
	}
	if d.Graph.RootID != f.root.ID {
		t.Fatalf("draft root = %q, want caller project %q", d.Graph.RootID, f.root.ID)
	}
}

// 项目草稿首次发布走 relay 到主控，是 L2（无需审批），且必须带上项目 root。
func TestWorkerGatewayPublishesLocalDraftAsProjectScope(t *testing.T) {
	f := newWorkerGatewayFixture(t)
	seedScopedDraft(t, f.svc.LocalWorkflows, "wf-local", f.root.ID)
	rec := f.do(t, http.MethodPost, "/local/api/agent/workflows/wf-local/publish", f.chatTok, `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("publish = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if f.relay.published.WorkflowID != "wf-local" {
		t.Fatalf("relay publish workflow = %q, want wf-local", f.relay.published.WorkflowID)
	}
	if f.relay.published.RootID != f.root.ID {
		t.Fatalf("relay publish root = %q, want %q", f.relay.published.RootID, f.root.ID)
	}
}

// 没有项目归属的草稿仍然是 global 发布：必须停在审批门，不能悄悄 relay 出去。
func TestWorkerGatewayGlobalDraftStillRequiresApproval(t *testing.T) {
	f := newWorkerGatewayFixture(t)
	seedScopedDraft(t, f.svc.LocalWorkflows, "wf-global", "")
	rec := f.do(t, http.MethodPost, "/local/api/agent/workflows/wf-global/publish", f.chatTok, `{}`)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("global publish = %d, want 501: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := out["action_kind"]; got != string(agentgw.ActionWorkflowPublishGlobal) {
		t.Fatalf("action_kind = %v, want %s", got, agentgw.ActionWorkflowPublishGlobal)
	}
	if f.relay.published.WorkflowID != "" {
		t.Fatalf("global draft must not reach the relay, got %+v", f.relay.published)
	}
}

// agent 编辑本地草稿前要能读到它：snapshot 必须先从 worker 本地库取。
func TestWorkerGatewaySnapshotReadsLocalDraft(t *testing.T) {
	f := newWorkerGatewayFixture(t)
	seedScopedDraft(t, f.svc.LocalWorkflows, "wf-snap", f.root.ID)
	rec := f.do(t, http.MethodGet, "/local/api/agent/workflows/wf-snap", f.chatTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("snapshot = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Draft kanban.WorkflowDraft `json:"draft"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Draft.WorkflowID != "wf-snap" {
		t.Fatalf("snapshot draft = %q, want wf-snap", out.Draft.WorkflowID)
	}
}
