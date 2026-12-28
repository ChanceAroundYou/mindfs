package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Old clients can retry task comments after project ownership has moved.
func TestProjectRetiredEntryCommentReplay(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ctx := t.Context()
	in := PostCommentServiceInput{RootID: f.root.ID, TaskID: "task-1", CommentID: "old-client-retry", Author: "user", Role: RoleUser, Body: "keep this instruction"}
	for i := 0; i < 2; i++ {
		if _, _, err := f.svc.PostComment(ctx, in); err != nil {
			t.Fatalf("submission %d: %v", i, err)
		}
		waitRouterLaneIdle(t, f.router, "task-1", false)
	}
	var count int
	var body string
	if err := f.store.db.QueryRowContext(ctx, `SELECT count(*), coalesce(max(body),'') FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+in.CommentID).Scan(&count, &body); err != nil {
		t.Fatal(err)
	}
	if count != 1 || body != in.Body {
		t.Fatalf("project messages=%d body=%q", count, body)
	}
	in.Body = "different instruction"
	if _, _, err := f.svc.PostComment(ctx, in); !errors.Is(err, ErrCommentConflict) {
		t.Fatalf("conflicting replay error=%v", err)
	}
	if calls := f.modelCalls(); calls != 0 {
		t.Fatalf("retired task router model calls=%d", calls)
	}
}

func TestProjectRetiredEntryReplayAfterProcessingAndRestart(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ctx := t.Context()
	in := PostCommentServiceInput{RootID: f.root.ID, TaskID: "task-1", CommentID: "processed-old-client", Author: "user", Role: RoleUser, Body: "process this instruction"}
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
	svc := NewService(f.svc.Roots)
	svc.SetWriterGate(NewWriterGate())
	svc.SetRouterConfig(RouterConfig{Mode: RouterModeOff, Agent: "claude", IdleClose: time.Hour})
	svc.SetRouterAgent(agent)
	store, err := svc.taskStore(f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	store.scopeSource = historicalScopes{}
	rs := svc.RouterServiceForRoot(f.root.ID)
	life, stop := context.WithCancel(ctx)
	defer stop()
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
	checkReplay := func(svc *Service, rs *RouterService, store *TaskStore) {
		t.Helper()
		if _, _, err := svc.PostComment(ctx, in); err != nil {
			t.Fatalf("same payload replay: %v", err)
		}
		waitRouterLaneIdle(t, rs, in.TaskID, false)
		changed := in
		changed.Body = "different instruction"
		if _, _, err := svc.PostComment(ctx, changed); !errors.Is(err, ErrCommentConflict) {
			t.Fatalf("different payload replay: %v", err)
		}
		changed = in
		changed.WorkflowChoice = CommentWorkflowChoiceDisabled
		if _, _, err := svc.PostComment(ctx, changed); !errors.Is(err, ErrCommentConflict) {
			t.Fatalf("different workflow replay: %v", err)
		}
		if pending, err := store.MessageQueue().ListPending(ctx, in.TaskID); err != nil || len(pending) != 0 {
			t.Fatalf("replay left pending instructions: %+v %v", pending, err)
		}
		var count int
		var body string
		if err := store.db.QueryRowContext(ctx, `SELECT count(*), coalesce(max(body),'') FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+in.CommentID).Scan(&count, &body); err != nil || count != 1 || body != in.Body {
			t.Fatalf("messages=%d body=%q err=%v", count, body, err)
		}
	}
	checkReplay(svc, rs, store)
	rs.Close()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	svc = NewService(f.svc.Roots)
	svc.SetWriterGate(NewWriterGate())
	svc.SetRouterConfig(RouterConfig{Mode: RouterModeCoordinate, Agent: "claude", IdleClose: time.Hour})
	svc.SetRouterAgent(agent)
	store, err = svc.taskStore(f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	store.scopeSource = historicalScopes{}
	defer store.Close()
	rs = svc.RouterServiceForRoot(f.root.ID)
	defer rs.Close()
	checkReplay(svc, rs, store)
	// Legacy settlements have no workflow fields. They still deduplicate
	// ordinary retries, but cannot stand in for an explicit selection.
	for _, key := range []string{"workflow_choice", "workflow_version_id"} {
		if _, err := store.db.ExecContext(ctx, `UPDATE project_task_cutover_claims
 SET evidence_json=json_remove(evidence_json,?) WHERE task_id=? AND effect_id=?`, "$."+key, in.TaskID, "task-instruction:"+in.CommentID); err != nil {
			t.Fatal(err)
		}
	}
	checkReplay(svc, rs, store)
	if _, err := store.db.ExecContext(ctx, `UPDATE project_task_cutover_claims
 SET evidence_json=json_set(evidence_json,'$.request_id','dialog:unknown') WHERE task_id=? AND effect_id=?`, in.TaskID, "task-instruction:"+in.CommentID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.PostComment(ctx, in); !errors.Is(err, ErrProjectCutoverEvidenceMissing) {
		t.Fatalf("unverified claim replay: %v", err)
	}
	agent.mu.Lock()
	defer agent.mu.Unlock()
	if len(agent.sessions) != 1 || agent.sessions[0] != f.main.SessionKey {
		t.Fatalf("model sessions=%v, want one project session", agent.sessions)
	}
}
