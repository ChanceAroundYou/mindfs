package app

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agentgw"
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
}
