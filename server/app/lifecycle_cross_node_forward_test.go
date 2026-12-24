package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
	"mindfs/server/internal/nodes"
)

type lifecycleCrossNodeFixture struct {
	t             *testing.T
	ctx           context.Context
	svc           *kanban.Service
	projects      *controlsync.ProjectMap
	owners        *controlsync.ProjectOwnerIndex
	link          *lifecyclePrimaryLink
	ownB          *kanban.ProjectOwnership
	refB          controlsync.ProjectRef
	rootA         fs.RootInfo
	rootB         fs.RootInfo
	taskA         string
	taskB         string
	callerToken   string
	nodeToken     string
	handler       *api.HTTPHandler
	targetHandler *api.HTTPHandler
	hookMu        sync.Mutex
	beforeStart   func(actionID string) error
	hookErr       error
	// targetLaunchOK 统计目标端真实启动入口返回 2xx 的请求数，独立于许可台账。
	targetLaunchOK int
}

func newLifecycleCrossNodeFixture(t *testing.T) *lifecycleCrossNodeFixture {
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
	refA, err := projects.RegisterRoot(controlsync.RootObservation{
		NodeID: "home", RootID: rootA.ID, RootInstance: "inst-a", Name: "A",
	})
	if err != nil {
		t.Fatalf("register root A: %v", err)
	}
	refB, err := projects.RegisterRoot(controlsync.RootObservation{
		NodeID: "worker1", RootID: rootB.ID, RootInstance: "inst-b", Name: "B",
	})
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
	ownB := kanban.NewProjectOwnership(storeB, "worker1", link)
	if _, err := ownB.PutProjectOwner(ctx, refB, "owner-1", 0); err != nil {
		t.Fatalf("put owner: %v", err)
	}
	if _, err := ownB.WriteProjectDecision(ctx, refB, kanban.ProjectDecisionWrite{
		RequestID: "dec-req-1", DecisionID: "dec-1", ExpectedVersion: 0,
		Kind: "project_policy", PayloadJSON: `{"version":1}`,
	}); err != nil {
		t.Fatalf("write initial decision: %v", err)
	}
	if _, err := owners.GrantWorkMandate(projects, refB, controlsync.ProjectMandate{
		ActorID: "acct-1", Role: string(actionclass.RoleChat), SessionKey: "sess-chat",
		Generation: 1, DecisionVersion: 1, Scopes: []string{actionclass.ScopeCrossNode},
		ExpiresAt: time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatalf("grant mandate: %v", err)
	}
	// 本机 rootA 也有完整归属与有效委托，用于验证合法本机操作未被阻断。
	if _, err := owners.AssignOwner(projects, refA, "owner-1"); err != nil {
		t.Fatalf("assign owner A: %v", err)
	}
	storeA, err := svc.TaskStoreForRoot(rootA.ID)
	if err != nil {
		t.Fatalf("task store A: %v", err)
	}
	ownA := kanban.NewProjectOwnership(storeA, "home", link)
	if _, err := ownA.PutProjectOwner(ctx, refA, "owner-1", 0); err != nil {
		t.Fatalf("put owner A: %v", err)
	}
	if _, err := ownA.WriteProjectDecision(ctx, refA, kanban.ProjectDecisionWrite{
		RequestID: "dec-req-a1", DecisionID: "dec-a1", ExpectedVersion: 0,
		Kind: "project_policy", PayloadJSON: `{"version":1}`,
	}); err != nil {
		t.Fatalf("write decision A: %v", err)
	}
	if _, err := owners.GrantWorkMandate(projects, refA, controlsync.ProjectMandate{
		ActorID: "acct-1", Role: string(actionclass.RoleChat), SessionKey: "sess-chat",
		Generation: 1, DecisionVersion: 1, Scopes: []string{actionclass.ScopeManage},
		ExpiresAt: time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatalf("grant mandate A: %v", err)
	}

	reg := agentgw.NewCallerRegistry()
	callerToken := reg.Issue(agentgw.CallerIdentity{
		UserID: "acct-1", NodeName: "home", RootID: rootA.ID,
		SessionKey: "sess-chat", Role: agentgw.RoleChat,
	})
	nodeToken := "node-secret-worker1"
	targetWM := newWorkspaceManager(ctx, sharedServices{
		callerRegistry: reg, projectMap: projects, projectOwnerIndex: owners,
		projectPrimaryLink: link, relayInstanceID: "inst-worker1",
	})
	targetWM.SetRole(nodeinfo.RoleWorker)
	targetWM.SetNodeIdentity("worker1", "worker1")
	targetWM.SetDispatchRemote(true, nodeToken)
	targetCtx := &api.AppContext{AccountDir: t.TempDir(), Kanban: svc}
	targetCtx.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "worker1"}, "acct-1")
	targetHandler := targetWM.NewHTTPHandler(targetCtx, "v-test")

	f := &lifecycleCrossNodeFixture{
		t: t, ctx: ctx, svc: svc, projects: projects, owners: owners,
		link: link, ownB: ownB, refB: refB, rootA: rootA, rootB: rootB,
		taskA: taskA.Task.ID, taskB: taskB.Task.ID,
		callerToken: callerToken, nodeToken: nodeToken, targetHandler: targetHandler,
	}
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isStart := strings.HasPrefix(r.URL.Path, "/api/tasks/") &&
			(strings.HasSuffix(r.URL.Path, "/start") || strings.HasSuffix(r.URL.Path, "/run-now"))
		if isStart {
			f.runBeforeStart(r.URL.Query().Get("action_id"))
		}
		tracked := &lifecycleStatusRecorder{ResponseWriter: w}
		targetHandler.Routes().ServeHTTP(tracked, r)
		if isStart && tracked.status >= http.StatusOK && tracked.status < http.StatusMultipleChoices {
			f.noteTargetLaunch()
		}
	}))
	t.Cleanup(targetSrv.Close)

	nodeStore, err := nodes.NewStoreAt(t.TempDir() + "/nodes.json")
	if err != nil {
		t.Fatalf("nodes store: %v", err)
	}
	if err := nodeStore.Replace([]nodes.NodeConnection{{
		ID: "worker1", Name: "worker1", URL: targetSrv.URL, Role: "worker",
	}}); err != nil {
		t.Fatalf("seed nodes: %v", err)
	}
	originWM := newWorkspaceManager(ctx, sharedServices{
		callerRegistry: reg, projectMap: projects, projectOwnerIndex: owners,
		projectPrimaryLink: link, relayInstanceID: "inst-home",
	})
	originWM.SetRole(nodeinfo.RoleController)
	originWM.SetNodeIdentity("home", "home")
	originWM.SetDispatchRemote(true, nodeToken)
	originCtx := &api.AppContext{AccountDir: t.TempDir(), Kanban: svc, Nodes: nodeStore}
	originCtx.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "acct-1")
	f.handler = originWM.NewHTTPHandler(originCtx, "v-test")
	wireApprovalLedger(originCtx, f.handler)
	return f
}

func (f *lifecycleCrossNodeFixture) setBeforeStart(fn func(actionID string) error) {
	f.hookMu.Lock()
	defer f.hookMu.Unlock()
	f.beforeStart = fn
}

func (f *lifecycleCrossNodeFixture) runBeforeStart(actionID string) {
	f.hookMu.Lock()
	fn := f.beforeStart
	f.hookMu.Unlock()
	if fn == nil {
		return
	}
	if err := fn(actionID); err != nil {
		f.hookMu.Lock()
		if f.hookErr == nil {
			f.hookErr = err
		}
		f.hookMu.Unlock()
	}
}

func (f *lifecycleCrossNodeFixture) takeHookErr() error {
	f.hookMu.Lock()
	defer f.hookMu.Unlock()
	err := f.hookErr
	f.hookErr = nil
	return err
}

func (f *lifecycleCrossNodeFixture) noteTargetLaunch() {
	f.hookMu.Lock()
	f.targetLaunchOK++
	f.hookMu.Unlock()
}

func (f *lifecycleCrossNodeFixture) targetLaunchCount() int {
	f.hookMu.Lock()
	defer f.hookMu.Unlock()
	return f.targetLaunchOK
}

func (f *lifecycleCrossNodeFixture) start(actionID string) *httptest.ResponseRecorder {
	return f.startVerb(actionID, "start")
}

func (f *lifecycleCrossNodeFixture) startVerb(actionID, verb string) *httptest.ResponseRecorder {
	f.t.Helper()
	target := "/local/api/agent/tasks/" + f.taskB + "/" + verb + "?root=" + f.rootB.ID +
		"&reason=" + verb + "&node=worker1&action_id=" + actionID + "&user=attacker"
	req := httptest.NewRequest(http.MethodPost, target,
		strings.NewReader(`{"root_id":"`+f.rootB.ID+`","reason":"start"}`))
	req.RemoteAddr = "127.0.0.1:50000"
	req.Host = "127.0.0.1:7331"
	req.Header.Set("X-MindFS-Local", "1")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-MindFS-Caller-Token", f.callerToken)
	rec := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rec, req)
	return rec
}

func (f *lifecycleCrossNodeFixture) targetRequest(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:50000"
	req.Host = "127.0.0.1:7331"
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.targetHandler.Routes().ServeHTTP(rec, req)
	return rec
}

func (f *lifecycleCrossNodeFixture) findRecord(actionID string) (actionclass.GrantRecord, bool) {
	return f.targetHandler.LifecycleTargetGate.Record(actionID)
}

// 1bc 跨节点生产调用链：请求经源端 NewHTTPHandler 授权后由
// agentgw.Router.DoNodeHeaders 转发到目标端真实处理器，目标端生产装配的
// TargetGate 在真实启动入口前消费许可并统计启动次数。
func TestLCCrossNodeForwardStartsOnceAndRefusesReplay(t *testing.T) {
	f := newLifecycleCrossNodeFixture(t)
	if f.targetHandler.LifecycleTargetGate == nil {
		t.Fatal("target NewHTTPHandler did not wire LifecycleTargetGate")
	}
	rec := f.start("act-valid")
	if rec.Code != http.StatusOK {
		t.Fatalf("valid start status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	got, ok := f.findRecord("act-valid")
	if !ok {
		t.Fatal("grant record act-valid not found")
	}
	if got.LaunchCount != 1 || got.State != actionclass.GrantInFlight || !got.LaunchAttempted {
		t.Fatalf("after valid start: count=%d state=%s attempted=%v", got.LaunchCount, got.State, got.LaunchAttempted)
	}
	if got.ActorID != "acct-1" || got.ActorRole != string(actionclass.RoleChat) {
		t.Fatalf("grant actor bound to %q/%q, want managed caller acct-1/chat (user query ignored)", got.ActorID, got.ActorRole)
	}
	if got.TaskID != f.taskB || got.ProjectID != f.refB.ProjectID || got.TargetNode != "worker1" ||
		got.RootID != f.rootB.ID || got.DecisionVersion != 1 || got.MandateGeneration != 1 {
		t.Fatalf("grant target/version binding mismatch: %+v", got)
	}
	if got.ExecutionInstance != "inst-worker1" || got.ConnectionID != "conn:home->worker1@inst-worker1" {
		t.Fatalf("grant connection/instance = %q/%q", got.ConnectionID, got.ExecutionInstance)
	}
	if got.ParamsDigest == "" || len(got.Scopes) != 1 || got.Scopes[0] != actionclass.ScopeCrossNode {
		t.Fatalf("grant params/scopes = %q/%v", got.ParamsDigest, got.Scopes)
	}

	replay := f.start("act-valid")
	if replay.Code < 400 {
		t.Fatalf("replay status = %d, want 4xx: %s", replay.Code, replay.Body.String())
	}
	if after, ok := f.findRecord("act-valid"); !ok || after.LaunchCount != 1 {
		t.Fatalf("replay launched again: ok=%v count=%d", ok, after.LaunchCount)
	}

	// 伪造许可：无节点令牌 401；带令牌但未登记许可 409；均不能新增启动。
	permitJSON, _ := json.Marshal(actionclass.ExecutionPermit{
		PermitID: "forged", ActionID: "act-valid", Granted: true, TargetNode: "worker1",
		ExecutionInstance: "inst-worker1", ConnectionID: "conn:home->worker1@inst-worker1",
		MandateGeneration: 1, DecisionVersion: 1,
	})
	startPath := "/api/tasks/" + f.taskB + "/start?root=" + f.rootB.ID
	forgedNoToken := f.targetRequest(http.MethodPost, startPath, `{"root_id":"`+f.rootB.ID+`"}`, map[string]string{
		"X-MindFS-Origin-Node":      "home",
		"X-MindFS-Execution-Permit": string(permitJSON),
	})
	if forgedNoToken.Code != http.StatusUnauthorized {
		t.Fatalf("forged permit without node token status = %d, want 401", forgedNoToken.Code)
	}
	forgedToken := f.targetRequest(http.MethodPost, startPath, `{"root_id":"`+f.rootB.ID+`"}`, map[string]string{
		"X-MindFS-Node-Token":       f.nodeToken,
		"X-MindFS-Origin-Node":      "home",
		"X-MindFS-Execution-Permit": `{"permit_id":"forged-2","action_id":"act-none","granted":true,"target_node":"worker1","execution_instance":"inst-worker1","connection_id":"conn:home->worker1@inst-worker1","mandate_generation":1,"decision_version":1}`,
	})
	if forgedToken.Code < 400 {
		t.Fatalf("unregistered permit with node token status = %d, want 4xx", forgedToken.Code)
	}
	if after, ok := f.findRecord("act-valid"); !ok || after.LaunchCount != 1 {
		t.Fatalf("forged permit launched: ok=%v count=%d", ok, after.LaunchCount)
	}
}

func TestLCCrossNodeForwardPreStartWithoutNewLaunch(t *testing.T) {
	cases := []struct {
		name       string
		wantStatus int
		prepare    func(f *lifecycleCrossNodeFixture, actionID string) error
	}{
		{
			name: "revoke", wantStatus: http.StatusForbidden,
			prepare: func(f *lifecycleCrossNodeFixture, _ string) error {
				_, err := f.owners.RevokeWorkMandate(f.refB.ProjectID, "acct-1", string(actionclass.RoleChat), "", "sess-chat")
				return err
			},
		},
		{
			name: "expire", wantStatus: http.StatusForbidden,
			prepare: func(f *lifecycleCrossNodeFixture, _ string) error {
				_, err := f.owners.GrantWorkMandate(f.projects, f.refB, controlsync.ProjectMandate{
					ActorID: "acct-1", Role: string(actionclass.RoleChat), SessionKey: "sess-chat",
					Generation: 2, DecisionVersion: 1, Scopes: []string{actionclass.ScopeCrossNode},
					ExpiresAt: time.Now().UTC().Add(-time.Minute),
				})
				return err
			},
		},
		{
			name: "stop", wantStatus: http.StatusForbidden,
			prepare: func(f *lifecycleCrossNodeFixture, actionID string) error {
				_, err := f.ownB.RequestProjectStop(f.ctx, f.refB, kanban.ProjectStopRequest{
					RequestID: "stop-" + actionID, ActionID: actionID,
					TargetNodeID: "worker1", TargetRootID: f.rootB.ID, Reachable: true,
				})
				return err
			},
		},
		{
			name: "stop-gate", wantStatus: http.StatusConflict,
			prepare: func(f *lifecycleCrossNodeFixture, actionID string) error {
				_, err := f.targetHandler.LifecycleTargetGate.Stop(f.ctx, actionID, "stop first")
				return err
			},
		},
		{
			name: "disconnect", wantStatus: http.StatusConflict,
			prepare: func(f *lifecycleCrossNodeFixture, actionID string) error {
				rec, ok := f.findRecord(actionID)
				if !ok {
					return errors.New("grant record missing before disconnect")
				}
				_, err := f.targetHandler.LifecycleTargetGate.Disconnect(f.ctx, rec.ConnectionID)
				return err
			},
		},
		{
			name: "cancel-first", wantStatus: http.StatusConflict,
			prepare: func(f *lifecycleCrossNodeFixture, actionID string) error {
				_, err := f.targetHandler.LifecycleTargetGate.Cancel(f.ctx, f.taskB, actionID, "cancel first")
				return err
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newLifecycleCrossNodeFixture(t)
			actionID := "act-" + tc.name
			invoked := false
			f.setBeforeStart(func(gotID string) error {
				invoked = true
				if gotID != actionID {
					return errors.New("hook action id mismatch: " + gotID)
				}
				return tc.prepare(f, gotID)
			})
			rec := f.start(actionID)
			if !invoked {
				t.Fatal("target start hook was not invoked; request did not reach real target entry")
			}
			if err := f.takeHookErr(); err != nil {
				t.Fatalf("%s hook: %v", tc.name, err)
			}
			if rec.Code != tc.wantStatus {
				t.Fatalf("%s status = %d, want %d: %s", tc.name, rec.Code, tc.wantStatus, rec.Body.String())
			}
			got, ok := f.findRecord(actionID)
			if !ok {
				t.Fatalf("%s grant record missing", tc.name)
			}
			if got.LaunchCount != 0 || got.LaunchAttempted || got.State == actionclass.GrantInFlight {
				t.Fatalf("%s launched despite invalidation: count=%d attempted=%v state=%s", tc.name, got.LaunchCount, got.LaunchAttempted, got.State)
			}
		})
	}
}

// run-now 与 start 同属任务启动入口，也必须经同一许可消费链路。
func TestLCCrossNodeForwardRunNowEntry(t *testing.T) {
	f := newLifecycleCrossNodeFixture(t)
	rec := f.startVerb("act-run-now", "run-now")
	if rec.Code != http.StatusOK {
		t.Fatalf("run-now status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	got, ok := f.findRecord("act-run-now")
	if !ok {
		t.Fatal("grant record act-run-now not found")
	}
	if got.LaunchCount != 1 || got.State != actionclass.GrantInFlight {
		t.Fatalf("run-now launch count=%d state=%s", got.LaunchCount, got.State)
	}
}

// 合法本机操作不携带跨节点许可，必须继续走原目标端入口。
func TestLCCrossNodeForwardKeepsLocalTaskStartUsable(t *testing.T) {
	f := newLifecycleCrossNodeFixture(t)
	target := "/local/api/agent/tasks/" + f.taskA + "/start?root=" + f.rootA.ID + "&reason=local"
	req := httptest.NewRequest(http.MethodPost, target,
		strings.NewReader(`{"root_id":"`+f.rootA.ID+`","reason":"local"}`))
	req.RemoteAddr = "127.0.0.1:50000"
	req.Host = "127.0.0.1:7331"
	req.Header.Set("X-MindFS-Local", "1")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-MindFS-Caller-Token", f.callerToken)
	rec := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("local task start status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

type lifecycleStatusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *lifecycleStatusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *lifecycleStatusRecorder) Write(data []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(data)
}
