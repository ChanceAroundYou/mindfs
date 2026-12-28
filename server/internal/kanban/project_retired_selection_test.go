package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestProjectRetiredSelectionReplayAfterRestart(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ctx := t.Context()
	in := PostCommentServiceInput{RootID: f.root.ID, TaskID: "task-1", CommentID: "selected-workflow", Author: "user", Role: RoleUser, Body: strings.Repeat("long instruction ", 1200) + "original ending", WorkflowChoice: CommentWorkflowChoiceSpecified, WorkflowVersionID: "workflow-debug@r1"}
	agent := &scriptedRouterAgent{final: "received", sessionKeys: []string{f.main.SessionKey}}
	f.svc.SetRouterAgent(agent)
	if _, _, err := f.svc.PostComment(ctx, in); err != nil {
		t.Fatal(err)
	}
	waitRouterLaneIdle(t, f.router, in.TaskID, false)
	var id string
	if err := f.store.db.QueryRowContext(ctx, `SELECT id FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+in.CommentID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	f.router.Close()
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	open := func() (*Service, *RouterService, *TaskStore) {
		t.Helper()
		svc := NewService(f.svc.Roots)
		svc.SetWriterGate(NewWriterGate())
		svc.SetRouterConfig(RouterConfig{Mode: RouterModeOff, Agent: "claude", IdleClose: time.Hour})
		svc.SetRouterAgent(agent)
		store, err := svc.taskStore(f.root.ID)
		if err != nil {
			t.Fatal(err)
		}
		store.scopeSource = historicalScopes{}
		return svc, svc.RouterServiceForRoot(f.root.ID), store
	}
	svc, rs, store := open()
	life, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- rs.ServeProjectDialog(life, f.main) }()
	waitForCondition(t, func() bool {
		receipt, err := store.ProjectInbox().GetReceipt(ctx, projectDialogInboxRequestID(id))
		return err == nil && receipt.State == ProjectInboxProcessed
	})
	stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("project dispatcher did not stop")
	}
	// Reconcile the processed receipt so the original task queue entry is removed.
	if _, _, err := svc.PostComment(ctx, in); err != nil {
		t.Fatalf("processed replay: %v", err)
	}
	waitRouterLaneIdle(t, rs, in.TaskID, false)
	pending, err := store.MessageQueue().ListPending(ctx, in.TaskID)
	if err != nil || len(pending) != 0 {
		t.Fatalf("queue after processing: %+v err=%v", pending, err)
	}
	check := func(svc *Service, rs *RouterService, store *TaskStore) {
		t.Helper()
		if _, _, err := svc.PostComment(ctx, in); err != nil {
			t.Fatalf("same selection: %v", err)
		}
		waitRouterLaneIdle(t, rs, in.TaskID, false)
		cases := []struct {
			name   string
			modify func(*PostCommentServiceInput)
		}{
			{"version", func(v *PostCommentServiceInput) { v.WorkflowVersionID = "workflow-debug@r2" }},
			{"choice", func(v *PostCommentServiceInput) {
				v.WorkflowChoice = CommentWorkflowChoiceDisabled
				v.WorkflowVersionID = ""
			}},
			{"long body suffix", func(v *PostCommentServiceInput) {
				v.Body = strings.Repeat("long instruction ", 1200) + "changed ending"
			}},
		}
		for _, tc := range cases {
			changed := in
			tc.modify(&changed)
			if _, _, err := svc.PostComment(ctx, changed); !errors.Is(err, ErrCommentConflict) {
				t.Errorf("%s replay error=%v, want conflict", tc.name, err)
			}
		}
		pending, err := store.MessageQueue().ListPending(ctx, in.TaskID)
		if err != nil || len(pending) != 0 {
			t.Fatalf("replay queue=%+v err=%v", pending, err)
		}
		var count int
		var body string
		if err := store.db.QueryRowContext(ctx, `SELECT count(*), coalesce(max(body),'') FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+in.CommentID).Scan(&count, &body); err != nil || count != 1 || body != in.Body {
			t.Fatalf("messages=%d body matches=%t err=%v", count, body == in.Body, err)
		}
	}
	check(svc, rs, store)
	rs.Close()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	svc, rs, store = open()
	defer store.Close()
	defer rs.Close()
	check(svc, rs, store)
	agent.mu.Lock()
	defer agent.mu.Unlock()
	if len(agent.sessions) != 1 || agent.sessions[0] != f.main.SessionKey {
		t.Fatalf("model sessions=%v, want exactly one project session", agent.sessions)
	}
}
