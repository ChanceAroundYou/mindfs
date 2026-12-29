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
		LocalListenAddr: "127.0.0.1:7433",
		NodeName:        "home",
		NodeID:          "home",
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
		headless:  reg.Issue(agentgw.CallerIdentity{UserID: "u1", NodeName: "home", RootID: root.ID, Role: agentgw.RoleLocalCLI}),
		approvals: approvals,
	}
}

func (f *governanceFixture) do(t *testing.T, method, target, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:50000"
	req.Host = "127.0.0.1:7433"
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

// 用户裁定（2026-12-12）：worker 彻底免审批。worker 的 L2 变更操作不再需要
// --confirm/--reason（原先退 409 warn_confirm），直接放行且保留审计标记。
// 留言入口已迁到 /messages（真值 message_queue）；审计标记是网关侧的治理
// 记录，经服务直读核对，不再依赖已退役的活动流读取路由。
func TestGatewayWorkerL2WriteAllowedWithoutConfirmAndAudits(t *testing.T) {
	f := newGovernanceFixture(t)
	target := "/local/api/agent/tasks/" + f.taskID + "/messages?reason=" + url.QueryEscape("progressing my own task")

	// 无 --confirm 也直接放行（原先退 409 warn_confirm / worker_confirm_required）。
	rec := f.do(t, http.MethodPost, target, f.workerTok, `{"root_id":"`+f.root.ID+`","body":"progress"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("worker write without confirm status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	// 审计标记保留：worker 自管操作仍落账（task_events），留言本体进 message_queue。
	store, err := f.svc.TaskStoreForRoot(f.root.ID)
	if err != nil {
		t.Fatalf("task store: %v", err)
	}
	events, err := store.ListEvents(context.Background(), f.taskID)
	if err != nil {
		t.Fatalf("list task events: %v", err)
	}
	found := false
	for _, event := range events {
		if event.Type == kanban.WorkerAuditEventType &&
			strings.Contains(event.Payload, "task.message") &&
			strings.Contains(event.Payload, "progressing my own task") {
			found = true
		}
	}
	if !found {
		t.Fatalf("worker audit event missing: %+v", events)
	}
	activities, err := f.svc.ListTaskActivities(context.Background(), f.root.ID, f.taskID)
	if err != nil {
		t.Fatalf("list activities: %v", err)
	}
	if len(activities) != 0 {
		t.Fatalf("worker audit must not write activity rows, got %+v", activities)
	}
	messages, err := f.svc.ActivityServiceForRoot(f.root.ID)
	if err != nil {
		t.Fatalf("activity service: %v", err)
	}
	queued, err := messages.TaskMessages(context.Background(), f.taskID, f.root.ID, "")
	if err != nil {
		t.Fatalf("task messages: %v", err)
	}
	if len(queued) == 0 || queued[0].Body != "progress" {
		t.Fatalf("worker message not queued: %+v", queued)
	}
}

// 统一任务消息接口的动作映射：POST/DELETE /messages 都是消息域 L2 task.message，
// GET（列表与单条）是只读；旧 /activities 不再映射到 task.message，避免旧路径
// 落入错误动作；普通任务 DELETE 仍是 L3 task.delete。
func TestTaskActionForUnifiedMessages(t *testing.T) {
	if got := taskActionFor(http.MethodPost, "/task_1/messages"); got != agentgw.ActionTaskMessage {
		t.Errorf("POST messages action = %q, want task.message", got)
	}
	if got := taskActionFor(http.MethodDelete, "/task_1/messages/msg_1"); got != agentgw.ActionTaskMessage {
		t.Errorf("DELETE messages/{id} action = %q, want task.message (not task.delete)", got)
	}
	if got := taskActionFor(http.MethodGet, "/task_1/messages"); got != agentgw.ActionRead {
		t.Errorf("GET messages action = %q, want read", got)
	}
	if got := taskActionFor(http.MethodGet, "/task_1/messages/msg_1"); got != agentgw.ActionRead {
		t.Errorf("GET messages/{id} action = %q, want read", got)
	}
	if got := taskActionFor(http.MethodPost, "/task_1/activities"); got == agentgw.ActionTaskMessage {
		t.Errorf("POST /activities must not map to task.message, got %q", got)
	}
	if got := taskActionFor(http.MethodDelete, "/task_1"); got != agentgw.ActionTaskDelete {
		t.Errorf("DELETE task action = %q, want task.delete", got)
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

func TestLocalCLILocalOnly(t *testing.T) {
	f := newGovernanceFixture(t)
	f.handler.NodeID = "local-id"
	for _, target := range []string{"", "home", "local-id", "remote"} {
		for _, action := range []string{"archive", "delete"} {
			method, path, body := http.MethodPost, "/local/api/agent/tasks/"+f.taskID+"/archive", `{"root_id":"`+f.root.ID+`","archived":false}`
			if action == "delete" {
				method, path, body = http.MethodDelete, "/local/api/agent/tasks/missing", ""
			}
			rec := f.do(t, method, path+"?root="+f.root.ID+"&node="+target, "", body)
			if target == "remote" {
				if rec.Code != 403 {
					t.Fatalf("remote %s: %d %s", action, rec.Code, rec.Body)
				}
			} else if (action == "archive" && rec.Code != 200) || (action == "delete" && rec.Code != 404) {
				t.Fatalf("local %s %s: %d %s", action, target, rec.Code, rec.Body)
			}
		}
	}
}

func TestGatewayHeadlessL3FailsClosed(t *testing.T) {
	f := newGovernanceFixture(t)
	rec := f.do(t, http.MethodDelete, "/local/api/agent/tasks/"+f.taskID, f.headless, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	body := decodeGovernanceBody(t, rec)
	if body["action_status"] != "fail_closed" || body["code"] != "operator_identity_required" {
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

// TestAgentTaskGatewayReplaysWebTaskList 钉住 CLI 网关与 Web 看板是同一后端：
// /local/api/agent/tasks 在本地节点回放到 /api/tasks handler，同一 root 下
// 按编号查询必须返回同一个任务。
func TestAgentTaskGatewayReplaysWebTaskList(t *testing.T) {
	f := newGovernanceFixture(t)
	r := chi.NewRouter()
	f.handler.registerLocalRoutes(r)
	r.Get("/api/tasks", f.handler.handleKanbanTasksList)

	target := "?root=" + url.QueryEscape(f.root.ID) + "&task_number=1&limit=1"
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path+target, nil)
		req.RemoteAddr = "127.0.0.1:50000"
		req.Host = "127.0.0.1:7433"
		req.Header.Set(localHeaderName, localHeaderValue)
		req.Header.Set(callerTokenHeaderName, f.chatTok)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	gateway := get("/local/api/agent/tasks")
	web := get("/api/tasks")
	if gateway.Code != http.StatusOK || web.Code != http.StatusOK {
		t.Fatalf("gateway=%d %s web=%d %s", gateway.Code, gateway.Body.String(), web.Code, web.Body.String())
	}

	type taskRef struct {
		ID         string `json:"id"`
		TaskNumber int    `json:"task_number"`
	}
	type listBody struct {
		Items []struct {
			Task taskRef `json:"task"`
		} `json:"items"`
	}
	decode := func(rec *httptest.ResponseRecorder) taskRef {
		var body listBody
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", rec.Body.String(), err)
		}
		if len(body.Items) != 1 {
			t.Fatalf("items=%d body=%s", len(body.Items), rec.Body.String())
		}
		return body.Items[0].Task
	}
	gwTask, webTask := decode(gateway), decode(web)
	if gwTask.ID == "" || gwTask.ID != webTask.ID || gwTask.TaskNumber != webTask.TaskNumber {
		t.Fatalf("gateway task=%+v web task=%+v", gwTask, webTask)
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

func TestGatewayOperatorProtectedRoutes(t *testing.T) {
	f := newGovernanceFixture(t)
	store, password := gatewayOperatorStore(t)
	f.handler.AppContext.Auth = store
	ctx := context.Background()
	db, err := kanban.NewTaskStore(f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	run := &kanban.Runflow{ID: "operator-gate", TaskID: f.taskID, Revision: 1, Graph: kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{ID: "gate", Kind: kanban.NodeKindHumanGate, Params: map[string]any{"prompt": "review"}}, {ID: "done", Kind: kanban.NodeKindNotify, Params: map[string]any{"message": "ok"}}}, Edges: []kanban.WorkflowEdge{{From: "gate", To: "done"}}}}
	if err := db.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.AdvanceRunflow(ctx, db, f.taskID); err != nil {
		t.Fatal(err)
	}
	// human-gate 路由已随统一 PendingAsk 端点下线；算子保护只剩 archive。
	for _, action := range []string{"archive"} {
		body := `{"root_id":"` + f.root.ID + `","node_id":"gate","decision":"approve","archived":false}`
		for _, verified := range []bool{false, true} {
			req := httptest.NewRequest(http.MethodPost, "/local/api/agent/tasks/"+f.taskID+"/"+action+"?root="+url.QueryEscape(f.root.ID), strings.NewReader(body))
			req.RemoteAddr = "127.0.0.1:50000"
			req.Host = "127.0.0.1:7433"
			req.Header.Set(localHeaderName, localHeaderValue)
			req.Header.Set("Content-Type", "application/json")
			want := http.StatusOK
			if verified {
				req.SetBasicAuth("admin", password)
			} else {
				req.Header.Set("X-MindFS-CLI-TTY", "1")
			}
			rec := httptest.NewRecorder()
			f.router.ServeHTTP(rec, req)
			if rec.Code != want {
				t.Fatalf("%s verified=%t status=%d want=%d response=%s", action, verified, rec.Code, want, rec.Body.String())
			}
		}
	}
}
