package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Exercise durable legacy inputs through the production recovery and dispatch paths.
func TestProjectRetiredRouterRecovery(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	ctx := t.Context()
	f.switchToProjectWithEvidence()
	msg, _, err := f.store.MessageQueue().Enqueue(ctx, QueuedMessage{ID: "retired-recovery", RootID: f.root.ID, TaskID: "task-1", TargetKind: MessageTargetRouter, State: MessageStateQueued, Body: "original legacy instruction", PayloadJSON: `{}`, IdempotencyKey: "clientmsg:retired-recovery"})
	if err != nil {
		t.Fatal(err)
	}
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventTurnSettled, TurnID: "retired-event", Summary: "original worker result"})
	// Recreate the service and database connection, retaining the same on-disk state.
	f.router.Close()
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	svc := NewService(f.svc.Roots)
	svc.SetWriterGate(NewWriterGate())
	svc.SetRouterConfig(RouterConfig{Mode: RouterModeOff, Agent: "claude", IdleClose: time.Hour})
	agent := &scriptedRouterAgent{final: "received", sessionKeys: []string{f.main.SessionKey, f.main.SessionKey}}
	svc.SetRouterAgent(agent)
	store, err := svc.taskStore(f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	store.scopeSource = historicalScopes{}
	defer store.Close()
	rs := svc.RouterServiceForRoot(f.root.ID)
	defer rs.Close()
	if err := rs.recoverRouterMessages(ctx); err != nil {
		t.Fatal(err)
	}
	waitRouterLaneIdle(t, rs, "task-1", false)
	if _, err := rs.ConsumeRouterEvents(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	waitRouterLaneIdle(t, rs, "task-1", false)
	var body string
	if err := store.db.QueryRowContext(ctx, `SELECT body FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+msg.ID).Scan(&body); err != nil || body != msg.Body {
		t.Fatalf("instruction body=%q err=%v", body, err)
	}
	receipt, err := store.ProjectInbox().GetReceipt(ctx, "router-event:"+ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT body FROM project_inbox_messages WHERE request_id=?`, receipt.RequestID).Scan(&body); err != nil || !strings.Contains(body, "original worker result") {
		t.Fatalf("event body=%q err=%v", body, err)
	}
	agent.mu.Lock()
	legacyCalls := len(agent.sessions)
	agent.mu.Unlock()
	if legacyCalls != 0 {
		t.Fatalf("retired router calls=%d", legacyCalls)
	}
	// Drive the project's real dialog consumer and check the prompt at the model boundary.
	life, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- rs.ServeProjectDialog(life, f.main) }()
	waitForCondition(t, func() bool {
		r, err := store.ProjectInbox().GetReceipt(ctx, receipt.RequestID)
		return err == nil && r.State == ProjectInboxProcessed
	})
	stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("project dispatcher did not stop")
	}
	agent.mu.Lock()
	defer agent.mu.Unlock()
	eventKey := (&ProjectContextTurn{ProjectID: f.main.ProjectID, ContextKey: f.main.ContextKey, Ref: f.main.Ref, background: true}).RuntimeSessionKey()
	if len(agent.sessions) != 2 || agent.sessions[0] != f.main.SessionKey || agent.sessions[1] != eventKey || eventKey == f.main.SessionKey {
		t.Fatalf("expected only project session calls, got %v", agent.sessions)
	}
	if len(agent.prompts) != 2 || !strings.Contains(agent.prompts[0], msg.Body) || !strings.Contains(agent.prompts[1], "original worker result") {
		t.Errorf("project model prompts = %v", agent.prompts)
	}
}
