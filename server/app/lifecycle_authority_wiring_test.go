package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
)

type lifecycleRootProvider struct {
	roots map[string]fs.RootInfo
}

func (p lifecycleRootProvider) GetRoot(rootID string) (fs.RootInfo, error) {
	root, ok := p.roots[rootID]
	if !ok {
		return fs.RootInfo{}, errors.New("root not found")
	}
	return root, nil
}

func (p lifecycleRootProvider) ListRoots() []fs.RootInfo {
	out := make([]fs.RootInfo, 0, len(p.roots))
	for _, root := range p.roots {
		out = append(out, root)
	}
	return out
}

type lifecyclePrimaryLink struct {
	available bool
}

func (l *lifecyclePrimaryLink) ProjectLinkAvailable() bool { return l.available }

func (l *lifecyclePrimaryLink) DeliverProjectForward(context.Context, kanban.ProjectForwardEnvelope) (kanban.ProjectReceipt, error) {
	return kanban.ProjectReceipt{}, errors.New("not used in lifecycle authority tests")
}

type lifecycleAuthorityFixture struct {
	t          *testing.T
	ctx        context.Context
	handler    *api.HTTPHandler
	svc        *kanban.Service
	projects   *controlsync.ProjectMap
	owners     *controlsync.ProjectOwnerIndex
	ownB       *kanban.ProjectOwnership
	link       *lifecyclePrimaryLink
	rootA      fs.RootInfo
	rootB      fs.RootInfo
	refB       controlsync.ProjectRef
	taskA      string
	taskB      string
	reg        *agentgw.CallerRegistry
	chatToken  string
	scopeToken string
}

func newLifecycleAuthorityFixture(t *testing.T) *lifecycleAuthorityFixture {
	t.Helper()
	ctx := context.Background()
	t.Setenv(kanban.TestTaskDBDirEnv, t.TempDir())
	rootA := fs.NewRootInfo("root-a", "root-a", t.TempDir())
	rootB := fs.NewRootInfo("root-b", "root-b", t.TempDir())
	svc := kanban.NewService(lifecycleRootProvider{roots: map[string]fs.RootInfo{rootA.ID: rootA, rootB.ID: rootB}})
	svc.SetWriterGate(kanban.NewWriterGate())
	svc.Workflows = kanban.NewWorkflowStore(t.TempDir())
	taskA, err := svc.CreateTask(ctx, kanban.CreateTaskInput{RootID: rootA.ID})
	if err != nil {
		t.Fatalf("create task A: %v", err)
	}
	taskB, err := svc.CreateTask(ctx, kanban.CreateTaskInput{RootID: rootB.ID})
	if err != nil {
		t.Fatalf("create task B: %v", err)
	}

	projects, err := controlsync.NewProjectMapAt(t.TempDir())
	if err != nil {
		t.Fatalf("project map: %v", err)
	}
	owners, err := controlsync.NewProjectOwnerIndexAt(t.TempDir())
	if err != nil {
		t.Fatalf("owner index: %v", err)
	}
	if _, err := projects.RegisterRoot(controlsync.RootObservation{NodeID: "home", RootID: rootA.ID, RootInstance: "inst-a", Name: "A"}); err != nil {
		t.Fatalf("register root A: %v", err)
	}
	refB, err := projects.RegisterRoot(controlsync.RootObservation{NodeID: "home", RootID: rootB.ID, RootInstance: "inst-b", Name: "B"})
	if err != nil {
		t.Fatalf("register root B: %v", err)
	}
	if _, err := owners.AssignOwner(projects, refB, "owner-1"); err != nil {
		t.Fatalf("assign owner: %v", err)
	}
	storeB, err := svc.TaskStoreForRoot(rootB.ID)
	if err != nil {
		t.Fatalf("task store B: %v", err)
	}
	link := &lifecyclePrimaryLink{available: true}
	ownB := kanban.NewProjectOwnership(storeB, "home", link)
	if _, err := ownB.PutProjectOwner(ctx, refB, "owner-1", 0); err != nil {
		t.Fatalf("put owner: %v", err)
	}
	if _, err := ownB.WriteProjectDecision(ctx, refB, kanban.ProjectDecisionWrite{
		RequestID: "dec-req-1", DecisionID: "dec-1", ExpectedVersion: 0,
		Kind: "project_policy", PayloadJSON: `{"version":1}`,
	}); err != nil {
		t.Fatalf("write initial decision: %v", err)
	}

	reg := agentgw.NewCallerRegistry()
	wm := newWorkspaceManager(ctx, sharedServices{
		callerRegistry:     reg,
		projectMap:         projects,
		projectOwnerIndex:  owners,
		projectPrimaryLink: link,
	})
	wm.SetRole(nodeinfo.RoleController)
	wm.SetNodeIdentity("home", "home")

	appCtx := &api.AppContext{AccountDir: t.TempDir(), Kanban: svc}
	appCtx.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "acct-1")
	handler := wm.NewHTTPHandler(appCtx, "v-test")
	wireApprovalLedger(appCtx, handler)

	return &lifecycleAuthorityFixture{
		t: t, ctx: ctx, handler: handler, svc: svc,
		projects: projects, owners: owners, ownB: ownB, link: link,
		rootA: rootA, rootB: rootB, refB: refB,
		taskA: taskA.Task.ID, taskB: taskB.Task.ID,
		reg: reg,
		chatToken: reg.Issue(agentgw.CallerIdentity{
			UserID: "acct-1", NodeName: "home", RootID: rootA.ID,
			SessionKey: "sess-chat", Role: agentgw.RoleChat,
		}),
		scopeToken: reg.Issue(agentgw.CallerIdentity{
			UserID: "acct-1", NodeName: "home", RootID: rootA.ID,
			SessionKey: "sess-chat", TaskID: taskA.Task.ID, Role: agentgw.RoleChat,
		}),
	}
}

func (f *lifecycleAuthorityFixture) do(method, target, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:50000"
	req.Host = "127.0.0.1:7331"
	req.Header.Set("X-MindFS-Local", "1")
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-MindFS-Caller-Token", token)
	}
	rec := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rec, req)
	return rec
}

func decodeLifecycleBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return out
}

func (f *lifecycleAuthorityFixture) messageB(targetNode, token string) *httptest.ResponseRecorder {
	target := "/local/api/agent/tasks/" + f.taskB + "/messages?root=" + f.rootB.ID + "&reason=progress"
	if targetNode != "" {
		target += "&node=" + targetNode
	}
	return f.do(http.MethodPost, target, token, `{"root_id":"`+f.rootB.ID+`","body":"hello"}`)
}

// 1c 生产装配：NewHTTPHandler 必须注入真实 Authorizer。缺委托与缺身份不能
// 静默放行；合法委托才允许执行。
func TestLCAuthorityProductionWiring(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	if f.handler.LocalAgentAuthority == nil {
		t.Fatal("NewHTTPHandler did not wire LocalAgentAuthority")
	}

	// 缺委托：跨根 chat 留言需要有效委托，403 mandate_missing。
	rec := f.messageB("", f.chatToken)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing mandate status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if body := decodeLifecycleBody(t, rec); body["code"] != string(actionclass.CodeMandateMissing) {
		t.Fatalf("missing mandate code = %v, want %s", body["code"], actionclass.CodeMandateMissing)
	}

	// 缺身份：无 token 的本地 CLI 没有可解析用户身份，必须拒绝。
	rec = f.messageB("", "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing identity status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if body := decodeLifecycleBody(t, rec); body["code"] != string(actionclass.CodeActorUnresolved) {
		t.Fatalf("missing identity code = %v, want %s", body["code"], actionclass.CodeActorUnresolved)
	}
}

func (f *lifecycleAuthorityFixture) grantMandate(gen, decisionVersion int64, scopes []string, expires time.Time) {
	f.t.Helper()
	if _, err := f.owners.GrantWorkMandate(f.projects, f.refB, controlsync.ProjectMandate{
		ActorID: "acct-1", Role: string(actionclass.RoleChat), SessionKey: "sess-chat",
		Generation: gen, DecisionVersion: decisionVersion, Scopes: scopes, ExpiresAt: expires,
	}); err != nil {
		f.t.Fatalf("grant mandate gen=%d: %v", gen, err)
	}
}

func (f *lifecycleAuthorityFixture) messageBWithQuery(query, token string) *httptest.ResponseRecorder {
	target := "/local/api/agent/tasks/" + f.taskB + "/messages?root=" + f.rootB.ID + "&reason=progress"
	if query != "" {
		target += "&" + query
	}
	return f.do(http.MethodPost, target, token, `{"root_id":"`+f.rootB.ID+`","body":"hello"}`)
}

// 跨项目消息按接收项目查委托。不存在的目标会话只用于验证请求能否进入
// 业务层，避免在授权测试中启动 Agent。
func TestLCAuthoritySessionSendTargetRoot(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	const path = "/local/api/agent/sessions/other-chat/messages"
	const body = `{"root_id":"root-b","message":"status"}`
	send := func(query, payload string) *httptest.ResponseRecorder {
		return f.do(http.MethodPost, path+query, f.chatToken, payload)
	}
	if rec := send("?root=root-b", body); rec.Code != http.StatusForbidden {
		t.Fatalf("missing mandate: %d %s", rec.Code, rec.Body)
	}
	f.grantMandate(1, 1, []string{actionclass.ScopeManage}, time.Now().Add(time.Hour))
	for _, tc := range []struct{ query, body string }{
		{"?root=root-b", body},
		{"", body},
		{"?root=root-b", `{"message":"status"}`},
	} {
		rec := send(tc.query, tc.body)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "session not found") {
			t.Errorf("target grant should reach session lookup: %d %s", rec.Code, rec.Body)
		}
	}
	for _, query := range []string{"?root=root-a", "?root=root-b&root=root-a", "?root=root-b&root_id=root-a"} {
		if rec := send(query, body); rec.Code != http.StatusBadRequest {
			t.Errorf("conflicting target %s: %d %s", query, rec.Code, rec.Body)
		}
	}
	if rec := send("?root=root-a", `{"root_id":"root-a","message":"status"}`); rec.Code != http.StatusForbidden {
		t.Errorf("grant for B applied to A: %d %s", rec.Code, rec.Body)
	}
}

func TestLCAuthoritySessionSendOnly(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	f.grantMandate(1, 1, []string{"session.send:receiver"}, time.Now().Add(time.Hour))
	send := func(key, token string) *httptest.ResponseRecorder {
		return f.do(http.MethodPost, "/local/api/agent/sessions/"+key+"/messages?root=root-b",
			token, `{"root_id":"root-b","message":"status"}`)
	}
	if rec := send("receiver", f.chatToken); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "session not found") {
		t.Errorf("send-only grant did not reach target: %d %s", rec.Code, rec.Body)
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"another destination": send("other", f.chatToken),
		"another sender":      send("receiver", f.scopeToken),
		"task management":     f.messageB("", f.chatToken),
		"session management":  f.do(http.MethodPost, "/local/api/agent/sessions/receiver/compact?root=root-b", f.chatToken, "{}"),
	} {
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if _, err := f.owners.RevokeWorkMandate(f.refB.ProjectID, "acct-1", string(actionclass.RoleChat), "", "sess-chat"); err != nil {
		t.Fatal(err)
	}
	if rec := send("receiver", f.chatToken); rec.Code != http.StatusForbidden {
		t.Errorf("revoked grant accepted: %d %s", rec.Code, rec.Body)
	}
}

func TestLCAuthorityMissingPrimaryLink(t *testing.T) {
	for _, role := range []nodeinfo.Role{nodeinfo.RoleWorker, nodeinfo.RoleEdge, nodeinfo.RoleController} {
		t.Run(string(role), func(t *testing.T) {
			f := newLifecycleAuthorityFixture(t)
			f.grantMandate(1, 1, []string{actionclass.ScopeManage}, time.Now().Add(time.Hour))
			wm := newWorkspaceManager(f.ctx, sharedServices{
				callerRegistry: f.reg, projectMap: f.projects, projectOwnerIndex: f.owners,
			})
			wm.SetRole(role)
			wm.SetNodeIdentity("home", "home")
			appCtx := &api.AppContext{AccountDir: t.TempDir(), Kanban: f.svc}
			appCtx.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "acct-1")
			f.handler = wm.NewHTTPHandler(appCtx, "v-test")
			want := http.StatusForbidden
			if role.IsController() {
				want = http.StatusOK
			}
			if rec := f.messageB("", f.chatToken); rec.Code != want {
				t.Fatalf("without primary link: status=%d want %d", rec.Code, want)
			}
		})
	}
}

func TestLCAuthorityValidMandateAndDecisionVersion(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	f.grantMandate(1, 1, []string{actionclass.ScopeManage}, time.Now().Add(time.Hour))
	rec := f.messageB("", f.chatToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid mandate status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	// 请求携带的版本落后于有效委托：拒绝。
	rec = f.messageBWithQuery("decision_version=999", f.chatToken)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("stale request version status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if body := decodeLifecycleBody(t, rec); body["code"] != string(actionclass.CodeMandateStale) {
		t.Fatalf("stale request version code = %v", body["code"])
	}
	// 项目决定版本推进后旧代次委托失效，必须重签更高代次。
	if _, err := f.ownB.WriteProjectDecision(f.ctx, f.refB, kanban.ProjectDecisionWrite{
		RequestID: "dec-req-2", DecisionID: "dec-2", ExpectedVersion: 1,
		Kind: "project_policy", PayloadJSON: `{"version":2}`,
	}); err != nil {
		t.Fatalf("advance decision: %v", err)
	}
	rec = f.messageB("", f.chatToken)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("decision advance status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if body := decodeLifecycleBody(t, rec); body["code"] != string(actionclass.CodeMandateStale) {
		t.Fatalf("decision advance code = %v", body["code"])
	}
	f.grantMandate(2, 2, []string{actionclass.ScopeManage}, time.Now().Add(time.Hour))
	rec = f.messageB("", f.chatToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("re-granted mandate status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func TestLCAuthorityRejectsExpiredRevokedStoppedAndOffline(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	f.grantMandate(1, 1, []string{actionclass.ScopeManage}, time.Now().Add(-time.Minute))
	rec := f.messageB("", f.chatToken)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expired mandate status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if body := decodeLifecycleBody(t, rec); body["code"] != string(actionclass.CodeMandateStale) {
		t.Fatalf("expired mandate code = %v", body["code"])
	}
	f.grantMandate(2, 1, []string{actionclass.ScopeManage}, time.Now().Add(time.Hour))
	if rec = f.messageB("", f.chatToken); rec.Code != http.StatusOK {
		t.Fatalf("fresh mandate status = %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := f.owners.RevokeWorkMandate(f.refB.ProjectID, "acct-1", string(actionclass.RoleChat), "", "sess-chat"); err != nil {
		t.Fatalf("revoke mandate: %v", err)
	}
	rec = f.messageB("", f.chatToken)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("revoked mandate status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if body := decodeLifecycleBody(t, rec); body["code"] != string(actionclass.CodeMandateStale) {
		t.Fatalf("revoked mandate code = %v", body["code"])
	}
	f.grantMandate(3, 1, []string{actionclass.ScopeManage}, time.Now().Add(time.Hour))
	if _, err := f.ownB.RequestProjectStop(f.ctx, f.refB, kanban.ProjectStopRequest{
		RequestID: "stop-1", ActionID: "act-stop", TargetNodeID: "home", TargetRootID: f.rootB.ID, Reachable: true,
	}); err != nil {
		t.Fatalf("request stop: %v", err)
	}
	rec = f.messageBWithQuery("action_id=act-stop", f.chatToken)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("stopped action status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if body := decodeLifecycleBody(t, rec); body["code"] != string(actionclass.CodeProhibited) {
		t.Fatalf("stopped action code = %v", body["code"])
	}
	if rec = f.messageB("", f.chatToken); rec.Code != http.StatusOK {
		t.Fatalf("other action should remain allowed, status = %d: %s", rec.Code, rec.Body.String())
	}
	f.link.available = false
	rec = f.messageB("", f.chatToken)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("offline status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if body := decodeLifecycleBody(t, rec); body["code"] != string(actionclass.CodeOwnershipUnavailable) {
		t.Fatalf("offline code = %v", body["code"])
	}
	f.link.available = true
	if rec = f.messageB("", f.chatToken); rec.Code != http.StatusOK {
		t.Fatalf("back online status = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestLCAuthorityApprovalBindingCannotReplay(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	f.grantMandate(1, 1, []string{"*"}, time.Now().Add(time.Hour))
	target := "/local/api/agent/tasks/" + f.taskB + "?root=" + f.rootB.ID + "&reason=cleanup"
	rec := f.do(http.MethodDelete, target, f.chatToken, "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("approval request status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	approvalID, _ := decodeLifecycleBody(t, rec)["approval_id"].(string)
	if approvalID == "" {
		t.Fatalf("missing approval_id: %s", rec.Body.String())
	}
	lifecycle := kanban.NewPendingAskApprovalLifecycle(f.svc, nil)
	if _, err := lifecycle.DecideTaskApproval(f.ctx, approvalID, kanban.PendingAskDecisionInput{
		Decision: kanban.PendingAskDecisionApprove, ActorRole: kanban.PendingAskActorUser, ActorUserID: "acct-1",
	}); err != nil {
		t.Fatalf("approve: %v", err)
	}
	reqWithApproval := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodDelete, target, nil)
		req.RemoteAddr = "127.0.0.1:50000"
		req.Host = "127.0.0.1:7331"
		req.Header.Set("X-MindFS-Local", "1")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-MindFS-Caller-Token", f.chatToken)
		req.Header.Set("X-MindFS-Approval-ID", approvalID)
		rec := httptest.NewRecorder()
		f.handler.Routes().ServeHTTP(rec, req)
		return rec
	}
	first := reqWithApproval()
	if first.Code < 200 || first.Code >= 300 {
		t.Fatalf("approved action status = %d, want 2xx: %s", first.Code, first.Body.String())
	}
	second := reqWithApproval()
	if second.Code != http.StatusForbidden {
		t.Fatalf("replayed approval status = %d, want 403: %s", second.Code, second.Body.String())
	}
	if body := decodeLifecycleBody(t, second); body["code"] != string(actionclass.CodeApprovalReplayed) {
		t.Fatalf("replay code = %v, want %s", body["code"], actionclass.CodeApprovalReplayed)
	}
}

// 目标端执行前复核钩子在生产装配里必须非空，并在决定版本推进后拒绝执行。
func TestLCTargetExecutionRecheckWired(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	if f.handler.TargetExecutionRecheck == nil {
		t.Fatal("NewHTTPHandler did not wire TargetExecutionRecheck")
	}
	f.grantMandate(1, 1, []string{"manage"}, time.Now().UTC().Add(time.Hour))
	req := actionclass.Request{
		Actor: actionclass.ManagedActor{
			UserID: "acct-1", Role: actionclass.RoleChat, NodeID: "home",
			RootID: f.rootA.ID, SessionKey: "sess-chat", Resolved: true,
			Source: actionclass.SourceManagedToken,
		},
		Action: actionclass.ActionTaskMessage,
		Target: actionclass.Target{
			ProjectRef: f.refB, NodeID: "home", RootID: f.rootB.ID,
			TaskID: f.taskB, SessionKey: "sess-chat",
		},
		DecisionVersion: 1,
	}
	if err := f.handler.TargetExecutionRecheck(f.ctx, req); err != nil {
		t.Fatalf("recheck with valid mandate: %v", err)
	}
	if _, err := f.ownB.WriteProjectDecision(f.ctx, f.refB, kanban.ProjectDecisionWrite{
		RequestID: "dec-req-2", DecisionID: "dec-2", ExpectedVersion: 1,
		Kind: "project_policy", PayloadJSON: `{"version":2}`,
	}); err != nil {
		t.Fatalf("advance decision: %v", err)
	}
	if err := f.handler.TargetExecutionRecheck(f.ctx, req); !errors.Is(err, actionclass.ErrMandateStale) {
		t.Fatalf("recheck after decision advance err=%v, want ErrMandateStale", err)
	}
}
