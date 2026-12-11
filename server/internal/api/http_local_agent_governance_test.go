package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"

	"github.com/go-chi/chi/v5"
)

type recordingApprovalCreator struct {
	mu    sync.Mutex
	calls []kanban.TaskApprovalRequest
	id    string
	err   error
}

func (r *recordingApprovalCreator) CreateTaskApproval(_ context.Context, in kanban.TaskApprovalRequest) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, in)
	if r.err != nil {
		return "", r.err
	}
	if r.id == "" {
		return "appr_test", nil
	}
	return r.id, nil
}

func (r *recordingApprovalCreator) lastCall() (kanban.TaskApprovalRequest, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) == 0 {
		return kanban.TaskApprovalRequest{}, false
	}
	return r.calls[len(r.calls)-1], true
}

type governanceFixture struct {
	handler   *HTTPHandler
	router    http.Handler
	svc       *kanban.Service
	root      fs.RootInfo
	taskID    string
	workerTok string
	chatTok   string
	headless  string
	approvals *recordingApprovalCreator
}

func newGovernanceFixture(t *testing.T) *governanceFixture {
	t.Helper()
	root := fs.NewRootInfo("root", "root", t.TempDir())
	svc := kanban.NewService(singleRootProviderT{root: root})
	svc.SetWriterGate(kanban.NewWriterGate())
	svc.Workflows = kanban.NewWorkflowStore(t.TempDir())
	detail, err := svc.CreateTask(context.Background(), kanban.CreateTaskInput{RootID: root.ID})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	reg := agentgw.NewCallerRegistry()
	approvals := &recordingApprovalCreator{}
	h := &HTTPHandler{
		AppContext:      &AppContext{Kanban: svc},
		LocalCLIToken:   "cli-secret",
		LocalListenAddr: "127.0.0.1:7433",
		NodeName:        "home",
		NodeRole:        nodeinfo.RoleController,
		CallerRegistry:  reg,
		ApprovalCreator: approvals,
	}
	r := chi.NewRouter()
	h.registerLocalRoutes(r)
	return &governanceFixture{
		handler: h, router: r, svc: svc, root: root, taskID: detail.Task.ID,
		workerTok: reg.Issue(agentgw.CallerIdentity{UserID: "u1", NodeName: "home", RootID: root.ID, SessionKey: "sess-w", TaskID: detail.Task.ID, Role: agentgw.RoleWorker}),
		chatTok:   reg.Issue(agentgw.CallerIdentity{UserID: "u1", NodeName: "home", RootID: root.ID, SessionKey: "sess-c", Role: agentgw.RoleChat}),
		headless:  reg.Issue(agentgw.CallerIdentity{UserID: "u1", NodeName: "home", RootID: root.ID, Role: agentgw.RoleHeadless}),
		approvals: approvals,
	}
}

func (f *governanceFixture) do(t *testing.T, method, target, token, body string) *httptest.ResponseRecorder {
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

func decodeGovernanceBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return out
}

func TestGatewayWorkerL2WriteNeedsConfirmThenAudits(t *testing.T) {
	f := newGovernanceFixture(t)
	target := "/local/api/agent/tasks/" + f.taskID + "/activities"

	rec := f.do(t, http.MethodPost, target, f.workerTok, `{"body":"progress"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("without confirm status = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	body := decodeGovernanceBody(t, rec)
	if body["action_status"] != "warn_confirm" || body["code"] != "worker_confirm_required" {
		t.Fatalf("warn_confirm body = %v", body)
	}

	target += "?confirm=1&reason=" + url.QueryEscape("progressing my own task")
	rec = f.do(t, http.MethodPost, target, f.workerTok, `{"body":"progress"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("with confirm status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	list := f.do(t, http.MethodGet, "/local/api/agent/tasks/"+f.taskID+"/activities?root_id="+f.root.ID, f.chatTok, "")
	if list.Code != http.StatusOK {
		t.Fatalf("list activities status = %d: %s", list.Code, list.Body.String())
	}
	if !strings.Contains(list.Body.String(), "[Worker 自管操作] task.message: progressing my own task") {
		t.Fatalf("audit row missing from activity stream: %s", list.Body.String())
	}
}

func TestGatewayChatL3CreatesApproval(t *testing.T) {
	f := newGovernanceFixture(t)
	rec := f.do(t, http.MethodDelete, "/local/api/agent/tasks/"+f.taskID, f.chatTok, "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	body := decodeGovernanceBody(t, rec)
	if body["action_status"] != "pending_approval" || body["approval_id"] != "appr_test" {
		t.Fatalf("approval body = %v", body)
	}
	call, ok := f.approvals.lastCall()
	if !ok || call.ActionKind != "task.delete" || call.OriginTaskID != f.taskID {
		t.Fatalf("approval request = %+v ok=%v", call, ok)
	}
}

func TestGatewayHeadlessL3FailsClosed(t *testing.T) {
	f := newGovernanceFixture(t)
	rec := f.do(t, http.MethodDelete, "/local/api/agent/tasks/"+f.taskID, f.headless, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	body := decodeGovernanceBody(t, rec)
	if body["action_status"] != "fail_closed" || body["code"] != "headless_l3_denied" {
		t.Fatalf("fail-closed body = %v", body)
	}
}

func TestGatewayL3WithoutApprovalStoreFailsClosed(t *testing.T) {
	f := newGovernanceFixture(t)
	f.handler.ApprovalCreator = nil
	rec := f.do(t, http.MethodDelete, "/local/api/agent/tasks/"+f.taskID, f.chatTok, "")
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501: %s", rec.Code, rec.Body.String())
	}
	body := decodeGovernanceBody(t, rec)
	if body["code"] != "approval_store_not_ready" || body["action_status"] != "fail_closed" {
		t.Fatalf("approval-not-ready body = %v", body)
	}
}

func TestGatewayWorkflowPublishDraftFirstThenApproval(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceFixture(t)
	if _, err := f.svc.Workflows.CreateDraft(ctx, "wf-gw", f.root.ID, "agent", kanban.WorkflowDefinition{
		Nodes: []kanban.WorkflowNode{{ID: "a", Name: "a", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "seed"}}},
	}); err != nil {
		t.Fatalf("create draft: %v", err)
	}
	target := "/local/api/agent/workflows/wf-gw/publish"
	rec := f.do(t, http.MethodPost, target, f.chatTok, `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("first project publish status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	rec = f.do(t, http.MethodPost, target, f.chatTok, `{}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("overwrite publish status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	call, ok := f.approvals.lastCall()
	if !ok || call.ActionKind != "workflow.publish_overwrite" {
		t.Fatalf("overwrite approval = %+v ok=%v", call, ok)
	}
}

func TestGatewayGlobalWorkflowPublishRequiresApproval(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceFixture(t)
	if _, err := f.svc.Workflows.CreateDraft(ctx, "wf-global", "", "agent", kanban.WorkflowDefinition{
		Nodes: []kanban.WorkflowNode{{ID: "a", Name: "a", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "seed"}}},
	}); err != nil {
		t.Fatalf("create draft: %v", err)
	}
	rec := f.do(t, http.MethodPost, "/local/api/agent/workflows/wf-global/publish", f.chatTok, `{}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("global publish status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	call, _ := f.approvals.lastCall()
	if call.ActionKind != "workflow.publish_global" {
		t.Fatalf("global approval = %+v", call)
	}
}

func TestGatewayReadAllowedForEveryRole(t *testing.T) {
	f := newGovernanceFixture(t)
	for _, tok := range []string{f.chatTok, f.workerTok, f.headless} {
		rec := f.do(t, http.MethodGet, "/local/api/agent/tasks?root="+f.root.ID, tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("read status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
	}
}
