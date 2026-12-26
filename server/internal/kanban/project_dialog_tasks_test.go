package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestProjectIntakeBoundaries(t *testing.T) {
	ctx := t.Context()
	f := newLCDialogActionFixture(t, "proj_intake", nil)
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	grant := &ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: lcVerifiedReadCap()}
	f.svc.SetProjectDialogReadGrant(grant)
	f.svc.SetApprovalCreator(&recordingKanbanApprovalCreator{})
	f.svc.SetApprovalUserProvider(func() string { return "acct" })
	calls := 0
	f.svc.ProjectTaskIntake = func(ctx context.Context, main ProjectContext, name, body string, check func() error) (string, error) {
		calls++
		if err := check(); err != nil {
			t.Fatal(err)
		}
		return "task_saved", errors.New("interrupted")
	}
	var late RouterToolSpec
	for _, source := range []string{"pilot", "revoked", "pending"} {
		f.svc.SetProjectDialogReadGrant(grant)
		origin := "workspace"
		if source == "pilot" {
			origin = source
		}
		msg, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Source: origin, Origin: ProjectDialogOriginUser, Timeline: "project-main", ClientMessageID: source, Body: "original"})
		if err != nil {
			t.Fatal(err)
		}
		f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			var create RouterToolSpec
			for _, tool := range req.Tools {
				if tool.Name == "project_create_task" {
					create = tool
				}
			}
			if source == "pilot" {
				if create.Handler != nil {
					t.Fatal("proposal message could create another task")
				}
			} else {
				if create.Handler == nil {
					t.Fatal("missing intake")
				}
				if source == "revoked" {
					f.svc.SetProjectDialogReadGrant(nil)
				}
				out, err := create.Handler(ctx, []byte(`{"name":"target"}`))
				if source == "revoked" {
					if err == nil || calls != 0 {
						t.Fatal("revoked intake allowed")
					}
				} else if err != nil || !strings.Contains(out, "project_handoff_pending") || !strings.Contains(out, "task_saved") {
					t.Fatalf("lost partial result: %s %v", out, err)
				}
				late = create
			}
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
		}
		res, err := f.svc.RunProjectDialogTurn(ctx, msg, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if late.Handler != nil {
			if _, err := late.Handler(WithProjectContextTurn(ctx, res.Turn), []byte(`{"name":"target"}`)); !errors.Is(err, ErrProjectContextTurnInactive) {
				t.Fatalf("late call: %v", err)
			}
		}
	}
	if calls != 1 {
		t.Fatalf("calls: %d", calls)
	}
}
