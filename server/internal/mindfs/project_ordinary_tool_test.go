package mindfs

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestProjectOrdinaryToolIdentityAndUserBoundary(t *testing.T) {
	f := newLCDialogActionFixture(t, "ordinary-tool", nil)
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.SetProjectDialogReadGrantSource(eventOwnerSource{&ProjectDialogReadGrant{WorkspaceOwner: true, ActorID: "owner", RootID: f.rootID, ProjectID: f.ref.ProjectID, Revision: f.ref.Revision, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: lcVerifiedReadCap()}})
	f.svc.SetApprovalCreator(&recordingKanbanApprovalCreator{})
	f.svc.SetApprovalUserProvider(func() string { return "acct" })
	calls := 0
	f.svc.ProjectTaskIntake = func(ctx context.Context, _ ProjectContext, _, body string, check func() error) (string, error) {
		calls++
		split, _ := ProjectTaskSplitFromContext(ctx)
		if body != "original" || split.Launch != "ordinary" || split.Goal != "subset" || split.Agent != "codex" || split.Model != "model" {
			t.Fatalf("split=%+v body=%q", split, body)
		}
		if err := check(); err != nil {
			t.Fatal(err)
		}
		return "task_test", nil
	}
	msg, _, err := f.svc.PostProjectDialogMessage(t.Context(), ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Source: "workspace", Origin: ProjectDialogOriginUser, Timeline: "project-main", ClientMessageID: "ordinary", Body: "original"})
	if err != nil {
		t.Fatal(err)
	}
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		for _, tool := range req.Tools {
			if tool.Name == "project_create_task" {
				raw := []byte(`{"name":"task","goal":"subset","launch":"ordinary","agent":"codex","model":"model"}`)
				out, err := tool.Handler(ctx, raw)
				if err != nil || !strings.Contains(out, "ordinary_launch_checked") {
					t.Fatalf("out=%s err=%v", out, err)
				}
				if _, err = tool.Handler(ctx, raw); err != nil {
					t.Fatal(err)
				}
				if _, err = tool.Handler(ctx, []byte(`{"name":"task","goal":"subset","launch":"ordinary","agent":"codex","model":"other"}`)); err == nil {
					t.Fatal("changed selection accepted")
				}
				bad := msg
				bad.Source = "pilot"
				env := routerToolEnv{}
				spec := env.projectCreateTask(mustTurn(ctx), bad)
				if _, err = spec.Handler(ctx, raw); err == nil {
					t.Fatal("non-user origin allowed")
				}
			}
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
	}
	if _, err = f.svc.RunProjectDialogTurn(t.Context(), msg, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("calls=%d", calls)
	}
}

func mustTurn(ctx context.Context) *ProjectContextTurn {
	turn, _ := ProjectContextTurnFromContext(ctx)
	return turn
}
