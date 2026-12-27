package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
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
		{"/tasks?root=root&node=fn", f.chatTok, `{"input":"execute"}`, 400},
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
