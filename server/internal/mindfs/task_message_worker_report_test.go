package mindfs

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestWorkerReportRecoveryWhileLaneBusy(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	if err := ensureProjectInstructionSchema(t.Context(), f.store.db); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// Simulate an enqueue before the project became available, then recovery
	// while an existing task turn occupies its lane.
	msg, _, err := f.store.MessageQueue().Enqueue(ctx, QueuedMessage{ID: "worker-recovery", RootID: f.root.ID, TaskID: "task-1", TargetKind: MessageTargetRouter, State: MessageStateQueued, Body: "progress from worker", PayloadJSON: `{"origin":"worker","source":"worker"}`, IdempotencyKey: "clientmsg:worker-recovery"})
	if err != nil {
		t.Fatal(err)
	}
	lane := f.router.lane("task-1")
	lane.mu.Lock()
	lane.running = true
	lane.mu.Unlock()
	defer func() { lane.mu.Lock(); lane.running = false; lane.mu.Unlock() }()
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.activity.scheduleInstructions(ctx, task, ""); err != nil {
		t.Fatal(err)
	}
	receipt, err := f.store.ProjectInbox().GetReceipt(ctx, "task-instruction:"+msg.ID)
	if err != nil || receipt.State != ProjectInboxReceived {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	var body string
	if err = f.store.db.QueryRowContext(ctx, `SELECT body FROM project_inbox_messages WHERE request_id=?`, receipt.RequestID).Scan(&body); err != nil || !strings.Contains(body, "worker_message") || !strings.Contains(body, msg.Body) {
		t.Fatalf("body=%q err=%v", body, err)
	}
	var count int
	if err = f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM project_instruction_changes WHERE message_id=?`, msg.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("user instructions=%d err=%v", count, err)
	}
	if err = f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+msg.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("dialog messages=%d err=%v", count, err)
	}
	target := ProjectInboxTarget{RootID: receipt.RootID, ProjectID: receipt.ProjectID, SessionKey: receipt.SessionKey, TaskID: receipt.TaskID, BindingVersion: receipt.BindingVersion}
	if _, _, err = f.store.ProjectInbox().Consume(ctx, ProjectInboxConsume{RequestID: receipt.RequestID, TurnID: "project-turn", Target: target}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = f.store.ProjectInbox().ConfirmProcessed(ctx, ProjectInboxProcessRequest{RequestID: receipt.RequestID, Evidence: "handled"}); err != nil {
		t.Fatal(err)
	}
	lane.mu.Lock()
	lane.running = false
	lane.mu.Unlock()
	if _, err = f.activity.scheduleInstructions(ctx, task, ""); err != nil {
		t.Fatal(err)
	}
	if err = f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM project_instruction_changes WHERE message_id=?`, msg.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("idle recovery created user instruction=%d err=%v", count, err)
	}
	if _, err = f.store.MessageQueue().GetMessage(ctx, msg.ID); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("queue message: %v", err)
	}
}

func TestNonUserMessageDoesNotBecomeInstruction(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	if err := ensureProjectInstructionSchema(t.Context(), f.store.db); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	msg, _, err := f.activity.PostTaskMessage(ctx, TaskMessageInput{RootID: f.root.ID, TaskID: "task-1", Body: "background", Origin: "background"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.activity.scheduleInstructions(ctx, task, ""); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM project_instruction_changes WHERE message_id=?`, msg.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("user instructions=%d err=%v", count, err)
	}
	if _, err = f.store.MessageQueue().GetMessage(ctx, msg.ID); err != nil {
		t.Fatalf("non-user message lost: %v", err)
	}
	if _, err = f.store.ProjectInbox().GetReceipt(ctx, "task-instruction:"+msg.ID); err == nil {
		t.Fatal("unrecognized origin routed as event")
	}
}

func TestWorkerReportNeedsOnlyProjectInbox(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.seedMain()
	ctx := t.Context()
	msg, _, err := f.activity.PostTaskMessage(ctx, TaskMessageInput{
		RootID: f.root.ID, TaskID: "task-1", Body: "status", Origin: "worker", Source: "worker",
	})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := f.store.ProjectInbox().GetReceipt(ctx, "task-instruction:"+msg.ID)
	if err != nil || receipt.State != ProjectInboxReceived {
		t.Fatalf("missing event: %+v %v", receipt, err)
	}
	state, err := f.store.ProjectCutover().ResolveTask(ctx, f.root.ID, "task-1")
	if err != nil || state.Binding.ProjectID != "" {
		t.Fatalf("report created execution state: %+v %v", state, err)
	}
}
