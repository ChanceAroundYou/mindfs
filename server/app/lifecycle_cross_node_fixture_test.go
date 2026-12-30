package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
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
	primary       *httptest.Server
	runner        *lifecycleRunner
	store         *kanban.TaskStore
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
	closeOn       string
}

func newLifecycleCrossNodeFixture(t *testing.T) *lifecycleCrossNodeFixture {
	t.Helper()
	return newLifecycleFixture(t, true)
}

func newLifecycleFixture(t *testing.T, withRun bool) *lifecycleCrossNodeFixture {
	t.Helper()
	ctx := context.Background()
	t.Setenv(kanban.TestTaskDBDirEnv, t.TempDir())
	rootA := fs.NewRootInfo("root-a", "root-a", t.TempDir())
	rootB := fs.NewRootInfo("root-b", "root-b", t.TempDir())
	svc := kanban.NewService(lifecycleRootProvider{roots: map[string]fs.RootInfo{rootA.ID: rootA}})
	svc.SetWriterGate(kanban.NewWriterGate())
	svc.Workflows = kanban.NewWorkflowStore(t.TempDir())
	taskA, err := svc.CreateTask(ctx, kanban.CreateTaskInput{RootID: rootA.ID})
	if err != nil {
		t.Fatalf("create task A: %v", err)
	}
	targetSvc := kanban.NewService(lifecycleRootProvider{roots: map[string]fs.RootInfo{rootB.ID: rootB}})
	targetSvc.SetWriterGate(kanban.NewWriterGate())
	targetSvc.Workflows = kanban.NewWorkflowStore(t.TempDir())
	runner := &lifecycleRunner{}
	targetSvc.SetWorkflowNodeRunner(runner)
	taskB, err := targetSvc.CreateTask(ctx, kanban.CreateTaskInput{RootID: rootB.ID})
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
	storeB, err := targetSvc.TaskStoreForRoot(rootB.ID)
	if err != nil {
		t.Fatalf("task store B: %v", err)
	}
	t.Cleanup(func() { storeB.Close() })
	t.Cleanup(func() { targetSvc.RouterServiceForRoot(rootB.ID).Close() })
	if withRun {
		run := &kanban.Runflow{ID: "run-b", TaskID: taskB.Task.ID, Revision: 1, Graph: kanban.WorkflowDefinition{
			Defaults: &kanban.WorkflowDefaults{Model: "sonnet"},
			Nodes:    []kanban.WorkflowNode{{ID: "work", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "isolated run"}}},
		}}
		if err := storeB.CreateRunflowAndSetEngine(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	targetMap, err := controlsync.NewProjectMapAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	targetRef, err := targetMap.RegisterRoot(controlsync.RootObservation{NodeID: "worker1", RootID: rootB.ID, RootInstance: "inst-b", Name: "B"})
	if err != nil || targetRef != refB {
		t.Fatalf("target ref: %+v %v", targetRef, err)
	}
	targetOwners, err := controlsync.NewProjectOwnerIndexAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := targetOwners.AssignOwner(targetMap, refB, "owner-1"); err != nil {
		t.Fatal(err)
	}

	ownB := kanban.NewProjectOwnership(storeB, "worker1", nil)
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
	t.Cleanup(func() { storeA.Close() })
	t.Cleanup(func() { svc.RouterServiceForRoot(rootA.ID).Close() })
	primaryB := kanban.NewProjectOwnership(storeA, "worker1", nil)
	if _, err := primaryB.PutProjectOwner(ctx, refB, "owner-1", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := primaryB.WriteProjectDecision(ctx, refB, kanban.ProjectDecisionWrite{RequestID: "primary-1", DecisionID: "dec-1", Kind: "project_policy", PayloadJSON: `{"version":1}`}); err != nil {
		t.Fatal(err)
	}
	ownA := kanban.NewProjectOwnership(storeA, "home", nil)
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
	primary := httptest.NewUnstartedServer(nil)
	t.Cleanup(primary.Close)
	targetWM := newWorkspaceManager(ctx, sharedServices{
		projectMap: targetMap, projectOwnerIndex: targetOwners, agentPrimaryURL: "http://" + primary.Listener.Addr().String(), relayInstanceID: "inst-worker1",
	})
	targetWM.SetRole(nodeinfo.RoleWorker)
	targetWM.SetNodeIdentity("worker1", "worker1")
	targetWM.SetDispatchRemote(true, nodeToken)
	targetCtx := &api.AppContext{AccountDir: t.TempDir(), Kanban: targetSvc}
	targetCtx.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "worker1"}, "acct-1")
	targetHandler := targetWM.NewHTTPHandler(targetCtx, "v-test")

	f := &lifecycleCrossNodeFixture{
		t: t, ctx: ctx, svc: targetSvc, projects: projects, owners: owners,
		store: storeB, runner: runner, primary: primary, ownB: ownB, refB: refB, rootA: rootA, rootB: rootB,
		taskA: taskA.Task.ID, taskB: taskB.Task.ID,
		callerToken: callerToken, nodeToken: nodeToken, targetHandler: targetHandler,
	}
	targetSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isStart := strings.HasPrefix(r.URL.Path, "/api/tasks/") &&
			(strings.HasSuffix(r.URL.Path, "/start") || strings.HasSuffix(r.URL.Path, "/run-now"))
		if isStart {
			f.runBeforeStart(r.URL.Query().Get("action_id"))
		}
		if r.URL.Path == f.closeOn {
			w.Header().Set("Connection", "close")
		}
		targetHandler.Routes().ServeHTTP(w, r)
	}))
	server, cancel := newWaitAwareServer("", targetSrv.Config.Handler)
	t.Cleanup(cancel)
	targetSrv.Config = server
	targetSrv.Start()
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
		relayInstanceID: "inst-home",
	})
	originWM.SetRole(nodeinfo.RoleController)
	originWM.SetNodeIdentity("home", "home")
	originWM.SetDispatchRemote(true, nodeToken)
	originCtx := &api.AppContext{AccountDir: t.TempDir(), Kanban: svc, Nodes: nodeStore}
	originCtx.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "acct-1")
	f.handler = originWM.NewHTTPHandler(originCtx, "v-test")
	wireApprovalLedger(originCtx, f.handler)
	primary.Config.Handler = f.handler.Routes()
	primary.Start()
	t.Cleanup(func() { f.targetLaunchCount() })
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

type lifecycleRunner struct{ calls atomic.Int32 }

func (r *lifecycleRunner) EnsureWorkflowNodeSession(_ context.Context, exec kanban.WorkflowNodeExecution) (string, error) {
	return "isolated-" + exec.RunflowNode.ID, nil
}

func (r *lifecycleRunner) RunWorkflowNode(context.Context, kanban.WorkflowNodeExecution) (kanban.WorkflowNodeResult, error) {
	r.calls.Add(1)
	return kanban.WorkflowNodeResult{Outcome: kanban.WorkflowNodeDone, Output: map[string]any{"summary": "ok"}}, nil
}

func (f *lifecycleCrossNodeFixture) targetLaunchCount() int {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	defer cancel()
	if err := f.svc.WaitRunflowIdle(ctx, f.rootB.ID, f.taskB); err != nil {
		f.t.Fatal(err)
	}
	rows, err := f.store.ListRunflowNodes(ctx, "run-b")
	count := int(f.runner.calls.Load())
	if err != nil || len(rows) != count {
		f.t.Fatalf("runner calls=%d rows=%+v err=%v", count, rows, err)
	}
	return count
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
