package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

type eventOwnerSource struct{ grant *ProjectDialogReadGrant }

func (g eventOwnerSource) ResolveProjectDialogReadGrant(context.Context, ProjectDialogReadGrantRequest) (*ProjectDialogReadGrant, error) {
	return g.grant, nil
}
func (g eventOwnerSource) ProjectOwnerAccess(context.Context, ProjectContext, string) bool {
	return g.grant.WorkspaceOwner
}

func TestProjectEventOwnerCanCreateAfterIndependentWork(t *testing.T) {
	ctx := t.Context()
	f := nativeDialogFixture(t, "follow", nil)
	main := f.binds["main"]
	f.svc.SetApprovalUserProvider(func() string { return "owner" })
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	grant := &ProjectDialogReadGrant{WorkspaceOwner: true, ActorID: "owner", RootID: f.rootID, ProjectID: main.ProjectID, RootPath: root.RootPath, RootInstance: main.RootInstance, Revision: main.Revision, MandateGeneration: 1, DecisionVersion: 1, Capability: lcVerifiedReadCap()}
	f.svc.SetProjectDialogReadGrantSource(eventOwnerSource{grant})
	msg, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", ClientMessageID: "origin", Body: "prepare research and independently check results"})
	if err != nil {
		t.Fatal(err)
	}
	rid := projectDialogInboxRequestID(msg.ID)
	if err = f.svc.consumeProjectDialogReceipt(ctx, main, msg, rid, rid); err != nil {
		t.Fatal(err)
	}
	var cards []string
	for i, title := range []string{"research", "review"} {
		split := WithProjectTaskSplit(ctx, ProjectTaskSplit{MessageID: msg.ID, Sequence: i})
		card, _, _, err := f.svc.CreateBoundProjectTaskOnce(split, CreateTaskInput{RootID: f.rootID, Name: title, Input: msg.Body}, main)
		if err != nil {
			t.Fatal(err)
		}
		cards = append(cards, card.Task.ID)
	}
	event, _, err := f.svc.PostProjectTaskEvent(ctx, main, lcTaskEventBatch(f.rootID, "wake-1", TaskWakeEvent{TaskID: cards[0], Reason: "progress", Summary: "untrusted worker text"}))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	f.svc.ProjectTaskIntake = func(ctx context.Context, m ProjectContext, name, body string, check func() error) (string, error) {
		calls++
		split, ok := ProjectTaskSplitFromContext(ctx)
		if !ok || split.MessageID != event.ID || split.Sequence != 2 || split.Goal != "compare the two results" || !split.CreateWorktree || body != "compare the two results" || m != main {
			t.Fatalf("background owner intake used an event as user text: %q %+v", body, split)
		}
		if err := check(); err != nil {
			t.Fatal(err)
		}
		return "saved", nil
	}
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		turn, ok := ProjectContextTurnFromContext(ctx)
		if !ok || !turn.LiveProjectOwner(ctx) || len(turn.projectTargets(ctx)) < 2 {
			t.Fatalf("live owner targets unavailable: turn=%v", turn)
		}
		for _, tool := range req.Tools {
			if tool.Name == "project_create_task" {
				for range 2 {
					if _, err := tool.Handler(ctx, []byte(`{"name":"next","goal":"compare the two results","task_seq":2,"create_worktree":true}`)); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
	}
	if _, err = f.svc.RunProjectDialogTurn(ctx, event, 5*time.Second); err != nil || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestProjectEventOwnerCanCreateWithoutOriginalWorkspaceMessage(t *testing.T) {
	ctx := t.Context()
	f := nativeDialogFixture(t, "owner_no_origin", nil)
	main := f.binds["main"]
	f.svc.SetApprovalUserProvider(func() string { return "owner" })
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	grant := &ProjectDialogReadGrant{WorkspaceOwner: true, ActorID: "owner", RootID: f.rootID, ProjectID: main.ProjectID, RootPath: root.RootPath, RootInstance: main.RootInstance, Revision: main.Revision, MandateGeneration: 1, DecisionVersion: 1, Capability: lcVerifiedReadCap()}
	f.svc.SetProjectDialogReadGrantSource(eventOwnerSource{grant})
	card, err := f.svc.CreateBoundProjectTask(ctx, CreateTaskInput{RootID: f.rootID, Name: "existing task", Input: "earlier independent work"}, main)
	if err != nil {
		t.Fatal(err)
	}
	taskID := card.Task.ID
	event, _, err := f.svc.PostProjectTaskEvent(ctx, main, lcTaskEventBatch(f.rootID, "owner-wake-no-origin", TaskWakeEvent{TaskID: taskID, Reason: "progress", Summary: "worker output is not input"}))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	f.svc.ProjectTaskIntake = func(ctx context.Context, _ ProjectContext, name, body string, check func() error) (string, error) {
		calls++
		split, ok := ProjectTaskSplitFromContext(ctx)
		if !ok || split.MessageID != event.ID || split.Sequence != 4 || split.Goal != "write an independent audit" || name != "audit" || body != split.Goal {
			t.Fatalf("bad autonomous intake: %q %q %+v", name, body, split)
		}
		if err := check(); err != nil {
			t.Fatal(err)
		}
		_, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Origin: ProjectDialogOriginUser, Source: "pilot", Timeline: "task-task_saved", ClientMessageID: "pilot-generated", Body: "propose"})
		return "task_saved", err
	}
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		turn, ok := ProjectContextTurnFromContext(ctx)
		if !ok || !turn.LiveProjectOwner(ctx) || turn.projectTargets(ctx)[taskID] == nil {
			t.Fatal("background turn lost live owner target access")
		}
		for _, tool := range req.Tools {
			if tool.Name == "project_create_task" {
				result, err := tool.Handler(ctx, []byte(`{"name":"audit","goal":"write an independent audit","task_seq":4}`))
				if err != nil || !strings.Contains(result, "proposal_queued") {
					t.Fatalf("intake: %s %v", result, err)
				}
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
			}
		}
		t.Fatal("missing project_create_task")
		return RouterAgentResult{}, nil
	}
	if _, err := f.svc.RunProjectDialogTurn(ctx, event, 5*time.Second); err != nil || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}
