package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agent"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
)

func TestLocalAgentProject(t *testing.T) {
	f := newGovernanceFixture(t)
	app := f.handler.AppContext
	app.runtimeUserID = "u1"
	app.ProjectPilotControl = &PilotControl{
		Workspace: func(ctx context.Context, root string) (ProjectWorkspace, error) {
			if root != f.root.ID {
				t.Fatalf("unexpected root %q", root)
			}
			return ProjectWorkspace{RootID: root, ProjectID: "p", Model: "codex gpt-6.3-astra", Token: "hidden", Active: true, Enabled: true, Ready: true, Busy: true, Pilot: "held", SessionKey: "hidden"}, nil
		},
		Snapshot: func(context.Context, kanban.ProjectPilotPreflight) (PilotSnapshot, error) {
			t.Fatal("unexpected takeover")
			return PilotSnapshot{}, nil
		},
	}
	const gateway = "/local/api/agent/project"
	get := f.do(t, "GET", gateway+"?root=root", f.chatTok, "")
	if get.Code != 200 || !strings.Contains(get.Body.String(), "gpt-6.3-astra") || strings.Contains(get.Body.String(), "hidden") {
		t.Fatalf("status: %d %s", get.Code, get.Body.String())
	}
	// An occupied project can retain a second card even if approvals are offline.
	// Check the actual handoff receipt so a queued card cannot pass as a started Run.
	rec := f.do(t, "POST", gateway+"/tasks?root=root", f.chatTok, `{"input":"execute"}`)
	var queued struct {
		Task    kanban.Task `json:"task"`
		Pending bool        `json:"project_handoff_pending"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &queued) != nil || !queued.Pending ||
		queued.Task.ID == "" || queued.Task.ID == f.taskID || queued.Task.RootID != f.root.ID ||
		queued.Task.Status != kanban.StatusPending || queued.Task.RunflowID != "" {
		t.Fatalf("expected new pending project card without a Run: %d %s", rec.Code, rec.Body)
	}
	for _, tc := range []struct {
		target, tok, body string
		want              int
	}{

		{"/tasks?root=foreign", f.chatTok, `{"input":"execute"}`, 403},
		{"/tasks?root=root", f.workerTok, `{"input":"execute"}`, 403},
		{"/tasks?root=root&node=fn", f.chatTok, `{"input":"execute"}`, http.StatusServiceUnavailable},
		{"/tasks?root=root", f.chatTok, `{"input":"x","workflow_version_id":"w"}`, 400},
		{"/select?root=root", f.chatTok, `{"agent":"invalid","model":"x"}`, 409},
		{"/select?root=root", f.workerTok, `{"agent":"codex","model":"x"}`, 403},
	} {
		rec := f.do(t, "POST", gateway+tc.target, tc.tok, tc.body)
		if rec.Code != tc.want {
			t.Fatalf("%s: got %d want %d: %s", tc.target, rec.Code, tc.want, rec.Body.String())
		}
	}
	app.runtimeUserID = "another-user"
	if rec := f.do(t, "GET", gateway+"?root=root", f.chatTok, ""); rec.Code != 403 {
		t.Fatalf("wrong profile: %d", rec.Code)
	}
}

func TestLocalProjectRenewRead(t *testing.T) {
	f := newGovernanceFixture(t)
	f.handler.AppContext.runtimeUserID = "u1"
	count := 0
	f.handler.AppContext.ProjectPilotControl = &PilotControl{Workspace: func(ctx context.Context, root string) (ProjectWorkspace, error) {
		return ProjectWorkspace{RootID: root, ProjectID: "p", Enabled: true, Ready: true, Access: PilotSnapshot{Generation: 3, ReadRenewable: count == 0, IssueRead: func(context.Context) error { count++; return nil }}}, nil
	}}
	operator := f.handler.CallerRegistry.Issue(agentgw.CallerIdentity{UserID: "u1", NodeName: "home", Role: agentgw.RoleOperator})
	const path = "/local/api/agent/project/renew-read?root=root"
	body := `{"project_id":"p","generation":3}`
	for _, tc := range []struct {
		token, body string
		status      int
	}{
		{f.chatTok, body, 403}, {operator, `{"project_id":"p","generation":2}`, 409},
		{operator, `{"project_id":"other","generation":3}`, 409}, {operator, `{"project_id":"p","generation":3,"task_id":"t"}`, 409},
		{operator, body, 204}, {operator, body, 409},
	} {
		if got := f.do(t, "POST", path, tc.token, tc.body); got.Code != tc.status {
			t.Fatalf("status %d want %d: %s", got.Code, tc.status, got.Body)
		}
	}
	if count != 1 {
		t.Fatalf("issued %d times", count)
	}
}

func TestLocalTaskRunsUsesRootID(t *testing.T) {
	f := newGovernanceFixture(t)
	rec := f.do(t, "GET", "/local/api/agent/tasks/"+f.taskID+"/runflow/nodes?root=root", f.chatTok, "")
	if rec.Code != 404 || strings.Contains(rec.Body.String(), "root_id required") {
		t.Fatalf("run lookup: %d %s", rec.Code, rec.Body)
	}
}

func TestProjectPeerCommands(t *testing.T) {
	source, target := newGovernanceFixture(t), newGovernanceFixture(t)
	for i, h := range []*HTTPHandler{source.handler, target.handler} {
		h.NodeID = []string{"from", "home"}[i]
		h.AppContext.runtimeUserID = "u1"
		h.DispatchRemoteEnabled = true
		h.DispatchNodeToken = "fixture-only"
	}
	target.handler.AppContext.ProjectPilotControl = &PilotControl{Workspace: func(ctx context.Context, root string) (ProjectWorkspace, error) {
		if root != "root" {
			t.Errorf("root %q", root)
		}
		return ProjectWorkspace{RootID: root, Model: "codex project", Token: "hidden", Enabled: true, Ready: true}, nil
	}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/project-command" {
			t.Error(r.URL.Path)
		}
		target.handler.handleProjectPeerCommand(w, r)
	}))
	defer srv.Close()
	router, err := agentgw.NewRouter(agentgw.RouterConfig{Nodes: func() []agentgw.Node { return []agentgw.Node{{ID: "home", Name: "primary", Role: "controller"}} }, PrimaryURL: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	source.handler.AgentRouter = router
	path := "/local/api/agent/project"
	// Even a valid fleet token and matching self-declared account cannot prove
	// that the originating caller is the owner of the selected account.
	status := source.do(t, "GET", path+"?node=primary&root=root", source.chatTok, "")
	if status.Code >= 200 && status.Code < 300 {
		t.Fatalf("unverified peer accepted: %d %s", status.Code, status.Body)
	}
	for _, body := range []string{
		`{"target":"home","account":"u1","root":"root","action":"project.router.status"}`,
		`{"target":"home","account":"u1","root":"root","action":"project.router.create_task","body":{"input":"check"}}`,
	} {
		r := httptest.NewRequest("POST", "/api/project-command?user=u1", strings.NewReader(body))
		r.Header.Set(dispatchNodeTokenHeader, "fixture-only")
		r.Header.Set(lifecycleOriginNodeHeaderName, "from")
		w := httptest.NewRecorder()
		target.handler.handleProjectPeerCommand(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("self-declared peer accepted: %d %s", w.Code, w.Body)
		}
	}
}

type projectPeerRefStub struct{ ref controlsync.ProjectRef }

func (p projectPeerRefStub) ResolveProjectRef(_, _ string) (controlsync.ProjectRef, error) {
	return p.ref, nil
}
func (p projectPeerRefStub) VerifyRef(ref controlsync.ProjectRef) error {
	if ref != p.ref {
		return errors.New("stale")
	}
	return nil
}

type projectPeerTestOwnership struct{ revoked, manage bool }

func (p *projectPeerTestOwnership) ResolveMandate(_ context.Context, q actionclass.MandateQuery) (actionclass.Mandate, error) {
	if p.revoked {
		return actionclass.Mandate{}, actionclass.ErrMandateStale
	}
	scopes := []string{actionclass.ScopeRead, actionclass.ScopeCrossNode}
	if p.manage {
		scopes = append(scopes, actionclass.ScopeManage)
	}
	return actionclass.Mandate{ActorID: q.Actor.UserID, ProjectID: q.Target.ProjectRef.ProjectID, Role: q.Actor.Role, Generation: 1, DecisionVersion: 1, Scopes: scopes}, nil
}
func (p *projectPeerTestOwnership) ActiveProhibitions(context.Context, actionclass.MandateQuery) ([]actionclass.Prohibition, error) {
	return nil, nil
}

func TestProjectPeerStatusViaPrimaryReceipt(t *testing.T) {
	source, target := newGovernanceFixture(t), newGovernanceFixture(t)
	for _, h := range []*HTTPHandler{source.handler, target.handler} {
		h.AppContext.runtimeUserID = "u1"
		h.DispatchRemoteEnabled = true
		h.DispatchNodeToken = "fixture-only"
	}
	source.handler.NodeID = "primary"
	target.handler.NodeRole = nodeinfo.RoleWorker
	target.handler.NodeID = "worker"
	ref := controlsync.ProjectRef{NodeID: "worker", RootID: "root", RootInstance: "instance-1", ProjectID: "project-1", Revision: 1}
	source.handler.ProjectRefs = projectPeerRefStub{ref: ref}
	ownership := &projectPeerTestOwnership{}
	source.handler.LocalAgentAuthority = actionclass.NewAuthorizer(projectPeerRefStub{ref: ref}, ownership)
	source.handler.TargetExecutionRecheck = func(context.Context, actionclass.Request) error { return nil }

	targetRef := ref
	target.handler.ProjectPeerStatusRecheck = func(_ context.Context, received controlsync.ProjectRef) error {
		if received != targetRef {
			return errors.New("stale project binding")
		}
		return nil
	}

	target.handler.AppContext.ProjectPilotControl = &PilotControl{Workspace: func(_ context.Context, root string) (ProjectWorkspace, error) {
		return ProjectWorkspace{RootID: root, Ready: true}, nil
	}}
	worker := httptest.NewServer(http.HandlerFunc(target.handler.handleProjectPeerCommand))
	defer worker.Close()
	workerURL, err := url.Parse(worker.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(workerURL)
	var consumed []byte
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/project-command/verify":
			consumed, _ = io.ReadAll(r.Body)
			r.Body = io.NopCloser(strings.NewReader(string(consumed)))
			source.handler.handleProjectPeerReceipt(w, r)
		case "/relay/worker/api/project-command":
			r.URL.Path = "/api/project-command"
			proxy.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer primary.Close()
	target.handler.AgentRouter, err = agentgw.NewRouter(agentgw.RouterConfig{PrimaryURL: primary.URL})
	if err != nil {
		t.Fatal(err)
	}
	source.handler.AgentRouter, err = agentgw.NewRouter(agentgw.RouterConfig{LocalBaseURL: primary.URL, Nodes: func() []agentgw.Node { return []agentgw.Node{{ID: "worker", Name: "worker", Role: "worker"}} }})
	if err != nil {
		t.Fatal(err)
	}
	got := source.do(t, http.MethodGet, "/local/api/agent/project?node=worker&root=root", source.chatTok, "")
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"ready":true`) {
		t.Fatalf("status: %d %s", got.Code, got.Body)
	}
	replay := httptest.NewRequest(http.MethodPost, "/api/project-command/verify?user=u1", strings.NewReader(string(consumed)))
	replay.Header.Set(dispatchNodeTokenHeader, "fixture-only")
	replayResult := httptest.NewRecorder()
	source.handler.handleProjectPeerReceipt(replayResult, replay)
	if replayResult.Code != http.StatusForbidden {
		t.Fatalf("receipt replay accepted: %d %s", replayResult.Code, replayResult.Body)
	}

	const create = "/local/api/agent/project/tasks?node=worker&root=root"
	const body = `{"input":"exact request","name":"analysis","request_id":"first"}`
	post := func(raw string) *httptest.ResponseRecorder {
		return source.do(t, http.MethodPost, create, source.chatTok, raw)
	}
	if rec := post(body); rec.Code != http.StatusForbidden {
		t.Fatalf("expected source to reject read-only grant, got %d: %s", rec.Code, rec.Body)
	}
	if rec := source.do(t, http.MethodPost, "/local/api/agent/project/select?node=worker&root=root", source.chatTok, `{"agent":"codex","model":"test-model"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("read-only grant selected a model: %d", rec.Code)
	}
	ownership.manage = true
	target.svc.SetApprovalCreator(&recordingApprovalCreator{})
	target.svc.SetApprovalUserProvider(func() string { return "u1" })
	main, err := target.svc.EnsureProjectContext(t.Context(), kanban.EnsureProjectContextInput{RootID: "root", Ref: ref, OwnerID: "owner", ContextKey: kanban.ProjectMainContextKey})
	if err != nil {
		t.Fatal(err)
	}
	target.handler.AppContext.ProjectPilotControl = &PilotControl{
		Workspace: func(context.Context, string) (ProjectWorkspace, error) {
			return ProjectWorkspace{Main: main, RootID: "root", Ready: true, Enabled: true, Active: true}, nil
		},
		Snapshot: func(context.Context, kanban.ProjectPilotPreflight) (PilotSnapshot, error) {
			return PilotSnapshot{}, errors.New("offline handoff")
		}}
	cli := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(cli, []byte(`#!/usr/bin/env python3
import json,sys
for line in sys.stdin:
    m=json.loads(line)
    if "id" not in m: continue
    result={"initialize":{"userAgent":"fixture/1.0.0"},"model/list":{"data":[{"id":"test-model","model":"test-model","displayName":"Fixture","isDefault":True}]},"thread/start":{"thread":{"id":"th-1"},"model":"test-model"},"account/read":{"account":{"type":"apiKey"}}}.get(m.get("method"),{})
    print(json.dumps({"id":m["id"],"result":result}),flush=True)
`), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK, Command: cli}}}
	app := target.handler.AppContext
	app.Agents = agent.NewPool(cfg)
	defer app.Agents.CloseAll()
	app.Prober = agent.NewProber(&cfg, app.Agents, 0)
	probe := app.Prober.ProbeOne(t.Context(), "codex")
	options := app.projectAgentOptions()
	if len(options) == 0 || len(options[0].Models) == 0 {
		t.Fatalf("no target model %s %s %s", probe.Error, probe.ProbeError, probe.ModelsError)
	}
	model := options[0].Models[0].ID
	selectBody, _ := json.Marshal(map[string]string{"agent": "codex", "model": model})
	rec := source.do(t, http.MethodPost, "/local/api/agent/project/select?node=worker&root=root", source.chatTok, string(selectBody))
	if rec.Code != 200 || target.svc.ProjectRouterConfig(ref).Model != model {
		t.Fatalf("selection %d %s", rec.Code, rec.Body)
	}
	var first string
	for i := 0; i < 2; i++ {
		rec := post(body)
		var out struct{ Task struct{ ID string } }
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Task.ID == "" || i > 0 && first != out.Task.ID {
			t.Fatalf("write #%d: %d %s", i, rec.Code, rec.Body)
		}
		first = out.Task.ID
	}
	stored, err := target.svc.TaskStoreForRoot("root")
	if err != nil {
		t.Fatal(err)
	}
	if task, err := stored.GetTask(t.Context(), first); err != nil || task.Name != "analysis" {
		t.Fatalf("target task missing %v", err)
	}
	if rec := post(strings.Replace(body, "exact", "changed", 1)); rec.Code == 200 {
		t.Fatal("conflicting retry allowed")
	}
	if rec := post(`{"agent":"codex","model":"other"}`); rec.Code != 400 {
		t.Fatal("different operation accepted")
	}
	targetRef.RootInstance = "instance-2"
	stale := source.do(t, http.MethodGet, "/local/api/agent/project?node=worker&root=root", source.chatTok, "")
	if stale.Code != http.StatusForbidden {
		t.Fatalf("stale instance accepted: %d %s", stale.Code, stale.Body)
	}

}

func TestProjectStatusSafeDispatchSummary(t *testing.T) {
	info := projectDialogSummary(kanban.WorkspaceExchange{ID: "internal", Sequence: 91, State: "consumed", Phase: "unknown", FailureCode: "tool_binding", Body: "private", Answer: "private", StartedAt: "start"})
	encoded, err := json.Marshal(info)
	if err != nil || strings.Contains(string(encoded), "private") || strings.Contains(string(encoded), "internal") || info["phase"] != "unknown" || info["failure_code"] != "tool_binding" || info["started_at"] != "start" {
		t.Fatalf("summary %s: %v", encoded, err)
	}
}
