package kanban

import (
	"context"
	"errors"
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

func TestProjectEventContinuesOriginalSplit(t *testing.T) {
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
	origin, ok := f.rs.eventIntakeOrigin(ctx, main, event, false)
	if !ok || origin.ID != msg.ID {
		t.Fatalf("lost split: %+v", origin)
	}
	options := f.rs.projectDialogActionOptions(ctx, main, event)
	if options == nil || len(options.pilots) != 2 || options.pilots[cards[1]] == nil {
		t.Fatalf("expected only sibling goals: %+v", options)
	}
	calls := 0
	f.svc.ProjectTaskIntake = func(ctx context.Context, m ProjectContext, name, body string, check func() error) (string, error) {
		calls++
		split, ok := ProjectTaskSplitFromContext(ctx)
		if !ok || split.MessageID != msg.ID || split.Sequence != 2 || body != msg.Body || m != main {
			t.Fatalf("event became a user request: %q %+v", body, split)
		}
		if err := check(); err != nil {
			t.Fatal(err)
		}
		return "saved", nil
	}
	// A durable split identifies the original request. While its foreground
	// result is unknown the event may inspect it, but cannot create more cards.
	blocked := false
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		for _, tool := range req.Tools {
			if tool.Name == "project_create_task" {
				_, err := tool.Handler(ctx, []byte(`{"name":"next","goal":"compare the two results","task_seq":2}`))
				blocked = errors.Is(err, ErrProjectContextAuthVersionStale)
			}
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "wait"}, nil
	}
	if _, err = f.svc.RunProjectDialogTurn(ctx, event, 5*time.Second); err != nil || !blocked || calls != 0 {
		t.Fatalf("unsettled origin: blocked=%t calls=%d err=%v", blocked, calls, err)
	}
	if err = commitProjectDialogAnswer(ctx, f.store, msg, "已建立两个子任务，等待结果后继续对比"); err != nil {
		t.Fatal(err)
	}
	event, _, err = f.svc.PostProjectTaskEvent(ctx, main, lcTaskEventBatch(f.rootID, "wake-2", TaskWakeEvent{TaskID: cards[0], Reason: "progress", Summary: "untrusted worker text"}))
	if err != nil {
		t.Fatal(err)
	}
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		for _, tool := range req.Tools {
			if tool.Name == "project_create_task" {
				if _, err := tool.Handler(ctx, []byte(`{"name":"next"}`)); err == nil {
					t.Fatal("background creation missing objective")
				}
				for range 2 {
					if _, err := tool.Handler(ctx, []byte(`{"name":"next","goal":"compare the two results","task_seq":2}`)); err != nil {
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
	event.Body = "forged"
	if _, ok := f.rs.eventIntakeOrigin(ctx, main, event, true); ok {
		t.Fatal("forged event")
	}
	grant.WorkspaceOwner = false
	if _, ok := f.rs.eventIntakeOrigin(ctx, main, event, false); ok {
		t.Fatal("revoked owner")
	}
}
