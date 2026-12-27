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
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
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
	h := mgr.NewHTTPHandler(ws, "test")
	wireApprovalLedger(ws, h)
	test := &lifecycleAuthorityFixture{t: t, handler: h}
	caller := reg.Issue(agentgw.CallerIdentity{UserID: ws.RuntimeUserID(), NodeName: lcGrantNodeID, RootID: root.ID, SessionKey: "chat-cli", Role: agentgw.RoleChat})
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
	if v := send("GET", "", "", 200); v["enabled"] != false || v["token"] != nil {
		t.Fatal(v)
	}
	send("POST", "/select", `{"agent":"claude","model":"missing"}`, 409)
	if f.projects.HasProjectHistory(lcGrantNodeID, root.ID) {
		t.Fatal("invalid model initialized project")
	}
	send("POST", "/select", `{"agent":"claude","model":"pilot-demo"}`, 200)
	if v := send("GET", "", "", 200); v["model"] != "claude pilot-demo" || v["occupied"] != false {
		t.Fatalf("model selection: %v", v)
	}
	if ws.Kanban.RouterConfig().Model == "pilot-demo" {
		t.Fatal("project selection changed global defaults")
	}

	// Explicitly issue the initial read mandate; creating a card must not grant it.
	before, err := ws.ProjectPilotControl.Workspace(ctx, root.ID)
	if err != nil || before.Access.IssueRead == nil {
		t.Fatalf("initial read: %v", err)
	}
	if err := before.Access.IssueRead(ctx); err != nil {
		t.Fatal(err)
	}
	out := send("POST", "/tasks", `{"name":"CLI takeover","input":"review pilot example"}`, 200)
	task := out["task"].(map[string]any)
	if task["root_id"] != root.ID || out["project_handoff_pending"] != nil {
		t.Fatalf("not handed off: %v", out)
	}
	id := fmt.Sprint(task["id"])
	own, err := ws.Kanban.ProjectPilotPreflight(ctx, root.ID, id)
	if err != nil || !own.ExplicitPilot || own.Owner != kanban.ProjectCutoverSideProject {
		t.Fatalf("owner: %+v %v", own, err)
	}
	view := send("GET", "", "", 200)
	if view["pilot_task"] != id || view["occupied"] != true || strings.Contains(fmt.Sprint(view), "review pilot example") {
		t.Fatal(view)
	}
	second := send("POST", "/tasks", `{"input":"another task"}`, 200)
	if second["project_handoff_pending"] != nil {
		t.Fatalf("second handoff: %v", second)
	}
	view = send("GET", "", "", 200)
	if len(view["pilots"].([]any)) != 2 {
		t.Fatalf("pilot statuses: %v", view)
	}
	list, err := ws.Kanban.ListTasks(ctx, root.ID, kanban.ListTasksOptions{})
	if err != nil || len(list) != 2 {
		t.Fatalf("task count=%d err=%v", len(list), err)
	}

	// A timed row from an older project workspace still has to match the
	// current owner. Its obsolete deadline must not gate the managed task.
	if _, err = ws.Kanban.ProjectPilotRevoke(ctx, root.ID, id, own.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err = ws.Kanban.ProjectPilotRegister(ctx, root.ID, id, own.Generation, ws.Kanban.ApprovalUser(), time.Second); err != nil {
		t.Fatal(err)
	}
	operator := reg.Issue(agentgw.CallerIdentity{UserID: ws.RuntimeUserID(), NodeName: lcGrantNodeID, Role: agentgw.RoleOperator})

	workspace, err := ws.ProjectPilotControl.Workspace(ctx, root.ID)
	if err != nil {
		t.Fatal(err)
	}
	mandate, found, err := f.owners.WorkMandate(workspace.ProjectID, workspace.Main.OwnerID, controlsync.ProjectReadMandateRole, "", "")
	if err != nil || !found {
		t.Fatalf("mandate: %+v %v", mandate, err)
	}

	denied := test.do("POST", "/local/api/agent/tasks?root="+root.ID, caller, `{"input":"unauthorized task"}`)
	if denied.Code != 403 {
		t.Fatalf("unauthorized task create: %d %s", denied.Code, denied.Body)
	}

	// Keep the caller's own, separate task creation grant.
	_, err = f.owners.GrantWorkMandate(f.projects, workspace.Main.Ref, controlsync.ProjectMandate{ActorID: ws.RuntimeUserID(), Role: "chat", SessionKey: "chat-cli", Generation: 1, DecisionVersion: mandate.DecisionVersion, Scopes: []string{"task.create"}, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = controlsync.IssueProjectReadMandate(f.owners, f.projects, workspace.Main.Ref, workspace.Main.OwnerID, mandate.Generation+1, mandate.DecisionVersion, time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	view = send("GET", "", "", 200)
	if view["read_renewable"] == true || view["active"] != true || view["read_generation"] != float64(mandate.Generation+1) {
		t.Fatalf("legacy owner lost access: %v", view)
	}
	pre, err := ws.Kanban.ProjectPilotPreflight(ctx, root.ID, id)
	if err != nil || !pre.Pilot.Eligible || !pre.PilotExpiresAt.IsZero() || pre.PilotRenewable {
		t.Fatalf("legacy task lost management: %+v %v", pre, err)
	}
	normal := test.do("POST", "/local/api/agent/tasks?root="+root.ID, caller, `{"input":"ordinary task with active authority"}`)
	if normal.Code != 200 {
		t.Fatalf("ordinary create: %d %s", normal.Code, normal.Body)
	}
	normalBody := decodeLifecycleBody(t, normal)
	if normalBody["project_handoff_pending"] != nil {
		t.Fatalf("ordinary task not handed off: %v", normalBody)
	}
	normalTask := normalBody["task"].(map[string]any)
	normalPre, err := ws.Kanban.ProjectPilotPreflight(ctx, root.ID, fmt.Sprint(normalTask["id"]))
	if err != nil || !normalPre.Pilot.Eligible {
		t.Fatalf("ordinary pilot: %+v %v", normalPre, err)
	}

	old, err := ws.Kanban.CreateTask(ctx, kanban.CreateTaskInput{RootID: root.ID, Name: "old card", Input: "preserve old card"})
	if err != nil {
		t.Fatal(err)
	}
	oldID := old.Task.ID
	prePath := "/local/api/agent/project/task-preflight?root=" + root.ID + "&project=" + workspace.ProjectID + "&task=" + oldID
	rec := test.do("GET", prePath, caller, "")
	if rec.Code != 200 {
		t.Fatalf("preflight: %d %s", rec.Code, rec.Body)
	}
	preflight := decodeLifecycleBody(t, rec)
	if preflight["binding_state"] != "none" || preflight["generation"] != float64(0) || preflight["can_takeover"] != true {
		t.Fatalf("old preflight: %v", preflight)
	}
	takeover := "/local/api/agent/project/takeover-task?root=" + root.ID
	takeBody := fmt.Sprintf(`{"project_id":%q,"task_id":%q,"binding_state":"none","generation":0}`, workspace.ProjectID, oldID)
	if rec = test.do("POST", takeover, caller, takeBody); rec.Code != 403 {
		t.Fatalf("chat took over: %d %s", rec.Code, rec.Body)
	}
	wrong := fmt.Sprintf(`{"project_id":%q,"task_id":%q,"binding_state":"bound","generation":0}`, workspace.ProjectID, oldID)
	if rec = test.do("POST", takeover, operator, wrong); rec.Code != 409 {
		t.Fatalf("wrong binding: %d %s", rec.Code, rec.Body)
	}
	if rec = test.do("POST", takeover, operator, takeBody); rec.Code != 204 {
		t.Fatalf("takeover: %d %s", rec.Code, rec.Body)
	}
	if rec = test.do("POST", takeover, operator, takeBody); rec.Code != 409 {
		t.Fatalf("replayed takeover: %d %s", rec.Code, rec.Body)
	}
	rec = test.do("GET", prePath, caller, "")
	registered := decodeLifecycleBody(t, rec)
	if rec.Code != 200 || registered["pilot_eligible"] != true || registered["pilot_expired"] != false || registered["pilot_renewable"] != false || registered["pilot_expires_at"] != nil || registered["action_authorization_required"] != true || registered["can_takeover"] != false {
		t.Fatalf("registered preflight: %v", registered)
	}
	oldPre, err := ws.Kanban.ProjectPilotPreflight(ctx, root.ID, oldID)
	if err != nil || !oldPre.Pilot.Eligible || oldPre.Owner != kanban.ProjectCutoverSideProject {
		t.Fatalf("old takeover: %+v %v", oldPre, err)
	}
}
