package api

import (
	"context"
	"strings"
	"testing"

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
	for _, tc := range []struct {
		target, tok, body string
		want              int
	}{
		{"/tasks?root=root", f.chatTok, `{"input":"execute"}`, 409},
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
