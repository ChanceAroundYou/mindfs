package app

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/mindfs"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/session"
)

// 走真实装配的本地网关和授权器，复用项目接管和审批；不连接外部模型。
func TestProjectCLIHandOff(t *testing.T) {
	useLCGrantCapabilityProvider(t)
	f := newLCGrantFixture(t)
	ctx := prmNewCtx(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := agent.Config{Agents: []agent.Definition{{Name: "claude", Command: exe, Protocol: agent.ProtocolClaudeSDK}}}
	f.shared.pool = agent.NewPool(cfg)
	reg := agentgw.NewCallerRegistry()
	f.shared.callerRegistry = reg
	mgr, ws := prmBuildWorkspaceRole(t, ctx, f.shared, nodeinfo.RoleController)
	ws.Prober = agent.NewProber(&cfg, f.shared.pool, 0)
	if err := ws.Prefs.UpdateAgentCustomModels("claude", []string{"pilot-demo"}); err != nil {
		t.Fatal(err)
	}
	root, err := ws.Dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := ws.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	chat, err := sessions.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	mgr.SetNodeIdentity(lcGrantNodeID, "主控")
	h := mgr.NewHTTPHandler(ws, "test")
	wireApprovalLedger(ws, h)
	test := &lifecycleAuthorityFixture{t: t, handler: h}
	caller := reg.Issue(agentgw.CallerIdentity{UserID: ws.RuntimeUserID(), NodeName: "主控", RootID: root.ID, SessionKey: chat.Key, Role: agentgw.RoleChat})
	send := func(verb, sub, body string, want int) map[string]any {
		t.Helper()
		rec := test.do(verb, "/local/api/agent/project"+sub+"?root="+root.ID, caller, body)
		if rec.Code != want {
			t.Fatalf("%s got %d want %d: %s", sub, rec.Code, want, rec.Body)
		}
		if want == 200 {
			return decodeLifecycleBody(t, rec)
		}
		return nil
	}
	// Status observes only. The first project write initializes this root.
	send("GET", "", "", 409)
	if f.projects.HasProjectHistory(lcGrantNodeID, root.ID) {
		t.Fatal("status initialized a project")
	}
	send("POST", "/select", `{"agent":"claude","model":"missing"}`, 409)
	if !f.projects.HasProjectHistory(lcGrantNodeID, root.ID) {
		t.Fatal("invalid model reset project")
	}
	send("POST", "/select", `{"agent":"claude","model":"pilot-demo"}`, 200)
	if v := send("GET", "", "", 200); v["enabled"] != true || v["active"] != true || v["token"] != nil || v["model"] != "claude pilot-demo" || v["occupied"] != nil {
		t.Fatalf("model selection: %v", v)
	}
	if ws.Kanban.RouterConfig().Model == "pilot-demo" {
		t.Fatal("project selection changed global defaults")
	}

	// No explicit read grant or activation precedes a project task.
	out := send("POST", "/tasks", `{"name":"CLI takeover","input":"review pilot example"}`, 200)
	task := out["task"].(map[string]any)
	if task["root_id"] != root.ID || out["project_handoff_pending"] != nil {
		t.Fatalf("not handed off: %v", out)
	}
	id := fmt.Sprint(task["id"])
	// The managed runtime uses a display name, while project references use
	// the stable node ID. No originating card or workflow is needed.
	reporter := reg.Issue(agentgw.CallerIdentity{UserID: ws.RuntimeUserID(), NodeName: "主控", RootID: root.ID, SessionKey: "progress", Role: agentgw.RoleWorker})
	rec := test.do("POST", "/local/api/agent/tasks/"+id+"/messages", reporter, `{"body":"progress"}`)
	if rec.Code != 200 {
		t.Fatalf("report to project task: %d %s", rec.Code, rec.Body)
	}
	message := decodeLifecycleBody(t, rec)["message"].(map[string]any)
	store, err := ws.Kanban.TaskStoreForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := store.ProjectInbox().GetReceipt(ctx, "task-instruction:"+fmt.Sprint(message["id"]))
	if err != nil || receipt.RootID != root.ID || receipt.State != mindfs.ProjectInboxReceived {
		t.Fatalf("missing project event: %+v %v", receipt, err)
	}
	own, err := ws.Kanban.ProjectTaskRoute(ctx, root.ID, id)
	if err != nil || !own.Eligible || own.Owner != mindfs.ProjectCutoverSideProject {
		t.Fatalf("owner: %+v %v", own, err)
	}
	view := send("GET", "", "", 200)
	if view["pilot_task"] != nil || view["occupied"] != nil || strings.Contains(fmt.Sprint(view), "review pilot example") {
		t.Fatal(view)
	}
	second := send("POST", "/tasks", `{"input":"another task"}`, 200)
	if second["project_handoff_pending"] != nil {
		t.Fatalf("second handoff: %v", second)
	}
	view = send("GET", "", "", 200)
	if len(view["managed_tasks"].([]any)) != 2 {
		t.Fatalf("pilot statuses: %v", view)
	}
	list, err := ws.Kanban.ListTasks(ctx, root.ID, mindfs.ListTasksOptions{})
	if err != nil || len(list) != 2 {
		t.Fatalf("task count=%d err=%v", len(list), err)
	}

	workspace, err := ws.ProjectPilotControl.Workspace(ctx, root.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Ordinary chat can repeatedly create, inspect and start local tasks without
	// a separately issued work mandate.
	for i := 0; i < 2; i++ {
		created := test.do("POST", "/local/api/agent/tasks?root="+root.ID, caller, `{"input":"ordinary task"}`)
		if created.Code != 200 {
			t.Fatalf("ordinary create %d: %d %s", i, created.Code, created.Body)
		}
		taskID := fmt.Sprint(decodeLifecycleBody(t, created)["task"].(map[string]any)["id"])
		for _, path := range []string{"/local/api/agent/tasks?root=" + root.ID, "/local/api/agent/tasks/" + taskID + "?root=" + root.ID} {
			response := test.do("GET", path, caller, "")
			if response.Code != 200 {
				t.Fatalf("read %s: %d %s", path, response.Code, response.Body)
			}
		}
		response := test.do("POST", "/local/api/agent/tasks/"+taskID+"/start?root="+root.ID, caller, `{}`)
		if response.Code != 200 {
			t.Fatalf("start: %d %s", response.Code, response.Body)
		}
	}
	other, err := ws.Dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	missingSession := reg.Issue(agentgw.CallerIdentity{UserID: ws.RuntimeUserID(), NodeName: "主控", RootID: root.ID, SessionKey: "missing", Role: agentgw.RoleChat})
	forged := reg.Issue(agentgw.CallerIdentity{UserID: "another-user", NodeName: "主控", RootID: root.ID, SessionKey: "forged", Role: agentgw.RoleChat})
	for _, tc := range []struct{ token, path string }{
		{caller, "/local/api/agent/tasks?root=" + other.ID},
		{caller, "/local/api/agent/tasks?root=" + root.ID + "&node=other-node"},
		{forged, "/local/api/agent/tasks?root=" + root.ID},
		{missingSession, "/local/api/agent/tasks?root=" + root.ID},
	} {
		response := test.do("POST", tc.path, tc.token, `{"input":"denied"}`)
		if response.Code != 403 {
			t.Fatalf("invalid actor or root: %d %s", response.Code, response.Body)
		}
	}
	version, err := mindfs.NewProjectOwnership(store, workspace.Main.Ref.NodeID, nil).ProjectDecisionVersion(ctx, workspace.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	ownership := mindfs.NewProjectOwnership(store, workspace.Main.Ref.NodeID, nil)
	_, err = ownership.RequestProjectStop(ctx, workspace.Main.Ref, mindfs.ProjectStopRequest{RequestID: "stop-local-task", ActionID: "blocked-local-task", TargetNodeID: workspace.Main.Ref.NodeID, TargetRootID: root.ID, Reachable: true})
	if err != nil {
		t.Fatal(err)
	}
	stopped := test.do("POST", "/local/api/agent/tasks?root="+root.ID+"&action_id=blocked-local-task", caller, `{"input":"stopped"}`)
	if stopped.Code != 403 {
		t.Fatalf("stopped: %d %s", stopped.Code, stopped.Body)
	}
	_, err = f.owners.GrantWorkMandate(f.projects, workspace.Main.Ref, controlsync.ProjectMandate{ActorID: ws.RuntimeUserID(), Role: "chat", SessionKey: chat.Key, Generation: 1, DecisionVersion: version, Scopes: []string{"task.create"}, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.owners.RevokeWorkMandate(workspace.ProjectID, ws.RuntimeUserID(), "chat", "", chat.Key); err != nil {
		t.Fatal(err)
	}
	reg.RevokeSession(chat.Key)
	response := test.do("GET", "/local/api/agent/tasks?root="+root.ID, caller, "")
	if response.Code != 401 {
		t.Fatalf("revoked session token: %d %s", response.Code, response.Body)
	}
	caller = reg.Issue(agentgw.CallerIdentity{UserID: ws.RuntimeUserID(), NodeName: "主控", RootID: root.ID, SessionKey: chat.Key, Role: agentgw.RoleChat})
	response = test.do("POST", "/local/api/agent/tasks?root="+root.ID, caller, `{"input":"revoked"}`)
	if response.Code != 403 {
		t.Fatalf("revoked: %d %s", response.Code, response.Body)
	}
}
