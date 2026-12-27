package app

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/api"
	"mindfs/server/internal/auth"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
)

func TestProjectProfileOwnerIsolation(t *testing.T) {
	for _, role := range []nodeinfo.Role{nodeinfo.RoleController, nodeinfo.RoleEdge, nodeinfo.RoleWorker} {
		t.Run(string(role), func(t *testing.T) { testProjectProfileOwnerIsolation(t, role) })
	}
}

func testProjectProfileOwnerIsolation(t *testing.T, role nodeinfo.Role) {
	useLCGrantCapabilityProvider(t)
	f := newLCGrantFixture(t)
	ctx := prmNewCtx(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f.shared.pool = agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude", Command: exe, Protocol: agent.ProtocolClaudeSDK}}})
	mgr, first := prmBuildWorkspaceRole(t, ctx, f.shared, role)
	mgr.SetBaseDir(t.TempDir())
	if _, err = f.shared.auth.Create("bob", "bob-secret", auth.RoleUser); err != nil {
		t.Fatal(err)
	}
	prev := workspaceBuildTestSeam
	defer func() { workspaceBuildTestSeam = prev }()
	workspaceBuildTestSeam = workspaceBuildSeam{routerAgent: func(*api.AppContext) kanban.RouterAgent { return newLCSupervisorAgent() }}
	second, err := mgr.Workspace("bob")
	if err != nil {
		t.Fatal(err)
	}
	spaces := []*api.AppContext{first, second}
	roots := make([]string, 2)
	ids := make([]string, 2)
	views := make([]api.ProjectWorkspace, 2)
	var ownerSource kanban.ProjectDialogReadGrantSource
	var ownerRequest kanban.ProjectDialogReadGrantRequest
	for i, ws := range spaces {
		dir := filepath.Join(t.TempDir(), "same-name")
		if err = os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		root, e := ws.Dirs.Upsert(dir)
		if e != nil {
			t.Fatal(e)
		}
		roots[i] = root.ID
		handler := mgr.NewHTTPHandler(ws, "test")
		if ws.Kanban.ApprovalCreator() != nil || ws.Kanban.ApprovalUser() != ws.RuntimeUserID() {
			t.Fatalf("profile %d: workspace identity should be wired before approval adapter", i)
		}
		routes := handler.Routes()
		call := func(method, path, body string, want int) map[string]any {
			t.Helper()
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, req)
			if rec.Code != want {
				t.Fatalf("profile %d %s %s: %d %s", i, method, path, rec.Code, rec.Body.String())
			}
			out := map[string]any{}
			if rec.Body.Len() > 0 {
				_ = json.Unmarshal(rec.Body.Bytes(), &out)
			}
			return out
		}
		path := "/api/project-workspace?root_id=" + root.ID
		cold := call("GET", path, "", 200)
		call("POST", path, fmt.Sprintf(`{"action":"message","body":"project work","request_id":"same","token":%q}`, cold["token"]), 204)
		view, e := ws.ProjectPilotControl.Workspace(ctx, root.ID)
		if e != nil || !view.Enabled || !view.Active {
			t.Fatalf("profile %d owner access: %+v %v", i, view, e)
		}
		views[i] = view
		if i == 0 {
			ownerSource = newProjectDialogReadGrantSource(mgr, ws.Kanban)
			ownerRequest = kanban.ProjectDialogReadGrantRequest{RootID: root.ID, RootPath: root.RootPath, ProjectID: view.Main.ProjectID, ContextKey: view.Main.ContextKey, OwnerID: view.Main.OwnerID, Ref: view.Main.Ref, Adapter: "claude"}
			grant, err := ownerSource.ResolveProjectDialogReadGrant(ctx, ownerRequest)
			if err != nil || grant == nil || !grant.WorkspaceOwner || !grant.ExpiresAt.IsZero() {
				t.Fatalf("owner without mandate: grant=%+v err=%v", grant, err)
			}
			ws.Kanban.SetApprovalUserProvider(func() string { return "another-account" })
			grant, err = ownerSource.ResolveProjectDialogReadGrant(ctx, ownerRequest)
			if err == nil && grant != nil && grant.WorkspaceOwner {
				t.Fatal("another account received owner grant")
			}
			ws.Kanban.SetApprovalUserProvider(ws.RuntimeUserID)
		}
		task := call("POST", "/api/tasks", fmt.Sprintf(`{"root_id":%q,"name":"own task %d","input":"requested work"}`, root.ID, i), 200)
		if task["project_handoff_pending"] != nil {
			t.Fatalf("profile %d handoff pending: %v", i, task)
		}
		item, ok := task["task"].(map[string]any)
		if !ok {
			t.Fatalf("missing task: %v", task)
		}
		ids[i] = fmt.Sprint(item["id"])
		pre, e := ws.Kanban.ProjectPilotPreflight(ctx, root.ID, ids[i])
		if e != nil || !pre.ExplicitPilot || pre.Owner != kanban.ProjectCutoverSideProject {
			t.Fatalf("profile %d ownership %+v %v", i, pre, e)
		}
		messages, e := ws.Kanban.ProjectDialogMessages(ctx, root.ID, view.Main.ProjectID, view.Main.ContextKey)
		if e != nil {
			t.Fatal(e)
		}
		proposed := false
		for _, msg := range messages {
			if msg.Source == "pilot" && msg.Timeline == "task-"+ids[i] {
				proposed = true
			}
		}
		if !proposed {
			t.Fatalf("profile %d task proposal missing", i)
		}
	}
	if roots[0] != roots[1] {
		t.Fatalf("expected same root ID: %q %q", roots[0], roots[1])
	}
	if views[0].Main.ProjectID == views[1].Main.ProjectID || views[0].Main.Ref.RootInstance == views[1].Main.Ref.RootInstance {
		t.Fatal("profiles shared project identity")
	}
	for i, ws := range spaces {
		tasks, e := ws.Kanban.ListTasks(ctx, roots[i], kanban.ListTasksOptions{})
		if e != nil || len(tasks) != 1 || tasks[0].ID != ids[i] {
			t.Fatalf("profile %d task leakage: %+v %v", i, tasks, e)
		}
	}
	// Explicit revocation in one account must not revoke the other account.
	ref := views[0].Main.Ref
	owner := views[0].Main.OwnerID
	_, err = f.owners.GrantWorkMandate(f.projects, ref, controlsync.ProjectMandate{ActorID: owner, Role: controlsync.ProjectReadMandateRole, Generation: 1, Scopes: []string{controlsync.ProjectReadMandateScope}, ExpiresAt: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	grant, err := ownerSource.ResolveProjectDialogReadGrant(ctx, ownerRequest)
	if err != nil || grant == nil || !grant.WorkspaceOwner || !grant.ExpiresAt.IsZero() {
		t.Fatalf("owner with expired mandate: grant=%+v err=%v", grant, err)
	}
	if _, err = controlsync.RevokeProjectReadMandate(f.owners, ref, owner, 1); err != nil {
		t.Fatal(err)
	}
	if grant, err = ownerSource.ResolveProjectDialogReadGrant(ctx, ownerRequest); err == nil || grant != nil {
		t.Fatalf("revoked owner grant accepted: %+v %v", grant, err)
	}
	for i, ws := range spaces {
		v, e := ws.ProjectPilotControl.Workspace(ctx, roots[i])
		if e != nil || v.Active != (i == 1) {
			t.Fatalf("profile %d revocation access=%v err=%v", i, v.Active, e)
		}
		pre, err := ws.Kanban.ProjectPilotPreflight(ctx, roots[i], ids[i])
		if err != nil || pre.Pilot.Eligible != (i == 1) {
			t.Errorf("profile %d after revocation: task eligible=%v err=%v", i, pre.Pilot.Eligible, err)
		}
		if ws.Kanban.ProjectTaskIntake == nil {
			t.Fatalf("profile %d lacks dialog task intake", i)
		}
		id, err := ws.Kanban.ProjectTaskIntake(kanban.WithProjectTaskSplit(ctx, kanban.ProjectTaskSplit{MessageID: "isolation-test", Sequence: 0}), v.Main, "dialog task", "new work", func() error { return nil })
		if i == 0 && err == nil {
			t.Fatal("revoked owner created a dialog task")
		}
		if i == 1 {
			if err != nil {
				t.Fatalf("other profile dialog task failed: %v", err)
			}
			pre, e := ws.Kanban.ProjectPilotPreflight(ctx, roots[i], id)
			if e != nil || pre.Owner != kanban.ProjectCutoverSideProject || !pre.ExplicitPilot {
				t.Fatalf("other profile dialog task not handed off: %+v %v", pre, e)
			}
			messages, err := ws.Kanban.ProjectDialogMessages(ctx, roots[i], v.Main.ProjectID, v.Main.ContextKey)
			if err != nil {
				t.Fatal(err)
			}
			replayCtx := kanban.WithProjectTaskSplit(ctx, kanban.ProjectTaskSplit{MessageID: "isolation-test", Sequence: 0})
			same, err := ws.Kanban.ProjectTaskIntake(replayCtx, v.Main, "dialog task", "new work", func() error { return nil })
			if err != nil || same != id {
				t.Fatalf("intake replay id=%s err=%v want=%s", same, err, id)
			}
			after, err := ws.Kanban.ProjectDialogMessages(ctx, roots[i], v.Main.ProjectID, v.Main.ContextKey)
			if err != nil || len(after) != len(messages) {
				t.Fatalf("intake replay repeated proposal: before=%d after=%d err=%v", len(messages), len(after), err)
			}
			tasks, err := ws.Kanban.ListTasks(ctx, roots[i], kanban.ListTasksOptions{})
			if err != nil || len(tasks) != 2 {
				t.Fatalf("intake replay created task: %+v %v", tasks, err)
			}
			if _, err = ws.Kanban.ProjectPilotRevoke(ctx, roots[i], id, pre.Generation); err != nil {
				t.Fatal(err)
			}
			if _, err = ws.Kanban.ProjectTaskIntake(replayCtx, v.Main, "dialog task", "new work", func() error { return nil }); err == nil {
				t.Fatal("revoked task was reaccepted")
			}
			afterRevoke, err := ws.Kanban.ListTasks(ctx, roots[i], kanban.ListTasksOptions{})
			if err != nil || len(afterRevoke) != 2 {
				t.Fatalf("revoked task recreated: %+v %v", afterRevoke, err)
			}
		}
	}
}
