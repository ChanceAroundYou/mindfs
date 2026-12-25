package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLCRouter228RejectChangedReplay(t *testing.T) {
	ctx := context.Background()
	svc, _, root := newLCService(t, newLCContextAgent(false))
	svc.SetProjectOwnerIndexPort(&lcOwnerIndex{owners: map[string]string{}})
	in := ProjectDialogMessageInput{RootID: root, Ref: lcRef(root, "dialog-check", "ri"),
		Body: "保留工作树", ClientMessageID: "one", ReplyID: "r1", Source: "desktop",
		Attachments: []ProjectDialogAttachment{{Ref: "a"}}}
	first, created, err := svc.PostProjectDialogMessage(ctx, in)
	if err != nil || !created {
		t.Fatalf("first message: %v created=%v", err, created)
	}
	other := in
	other.ClientMessageID, other.ReplyID = "two", "r2"
	if _, created, err := svc.PostProjectDialogMessage(ctx, other); err != nil || !created {
		t.Fatalf("new id: %v created=%v", err, created)
	}
	for name, mutate := range map[string]func(*ProjectDialogMessageInput){
		"body":       func(m *ProjectDialogMessageInput) { m.Body += "\n" },
		"attachment": func(m *ProjectDialogMessageInput) { m.Attachments = []ProjectDialogAttachment{{Ref: "b"}} },
		"mixed_ids":  func(m *ProjectDialogMessageInput) { m.ReplyID = "r2" },
		"source":     func(m *ProjectDialogMessageInput) { m.Source = "worker" },
	} {
		m := in
		mutate(&m)
		if _, created, err := svc.PostProjectDialogMessage(ctx, m); created || !errors.Is(err, ErrQueuedMessageConflict) {
			t.Errorf("%s: want conflict, got %v created=%v", name, err, created)
		}
	}
	if dupe, created, err := svc.PostProjectDialogMessage(ctx, in); err != nil || created || dupe.ID != first.ID {
		t.Fatalf("valid replay: %+v %v created=%v", dupe, err, created)
	}
	msgs, err := svc.ProjectDialogMessages(ctx, root, in.Ref.ProjectID, ProjectMainContextKey)
	if err != nil || len(msgs) != 2 || msgs[0].Body != in.Body {
		t.Fatalf("stored messages: %+v %v", msgs, err)
	}
}

func TestLCRouter228CollectorCannotInheritPreviousTask(t *testing.T) {
	// 调度器可以复用同一 goroutine 处理不同任务。
	event := &SituationBrief{Task: RouterBriefTask{ID: "first", RootID: "root"}, Event: &RouterBriefEvent{ID: "evt"}}
	routerTurnMessageAt(event, false, time.Time{})
	user := &SituationBrief{Task: RouterBriefTask{ID: "second", RootID: "root"}, Trigger: RouterBriefTrigger{Kind: RouterTriggerUserMessage, Ref: "msg2"}}
	c := newRouterTurnCollector(RouterConfig{})
	got := ensureCollectorReplyScope(c, user)
	if got.ScopeKey != "second" || got.MessageID != "msg2" || got.TurnKind != RouterReplyTurnUser {
		t.Fatalf("previous event inherited: %+v", got)
	}
	if _, _, err := synthesizeActions(nil, ""); !errors.Is(err, errRouterEmptyDecision) {
		t.Errorf("empty user reply silently accepted: %v", err)
	}
}
