package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestCoordinateCutoverPrecedesLegacyOriginGate(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventRunSettled, RunID: "no-receipt", TurnID: "no-origin"})
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	got := f.eventByID(t, "task-1", ev.ID)
	if got.Status != RouterEventPending || !strings.HasPrefix(got.LastError, routerCutoverHoldPrefix) {
		t.Fatalf("event must wait for project receipt, got %+v", got)
	}
}

func TestCoordinateProjectTurnSettledForward(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventTurnSettled, RunID: "run-1", TurnID: "turn-1", Summary: "worker finished", PayloadJSON: `{"node_run_id":"node-run-1"}`})
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	got := f.eventByID(t, "task-1", ev.ID)
	if got.Status != RouterEventPending {
		t.Fatalf("event before receipt: %+v", got)
	}
	receipt, err := f.store.ProjectInbox().GetReceipt(context.Background(), "router-event:"+ev.ID)
	if err != nil || receipt.State != ProjectInboxReceived {
		t.Fatalf("receipt: %+v, %v; event: %+v", receipt, err, got)
	}
	var body string
	if err := f.store.db.QueryRowContext(context.Background(), `SELECT body FROM project_inbox_messages WHERE request_id=?`, receipt.RequestID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{ev.ID, "node-run-1", "worker finished"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body %q missing %q", body, want)
		}
	}
	if f.modelCalls() != 0 {
		t.Fatalf("legacy model called")
	}
	// Replaying before processing reuses the durable inbox entry.
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	var count int
	if err := f.store.db.QueryRowContext(context.Background(), `SELECT count(*) FROM project_inbox_messages WHERE request_id=?`, receipt.RequestID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("replayed inbox count=%d err=%v", count, err)
	}
	frozen := f.freeze(2)
	if frozen.UnresolvedClaims != 1 {
		t.Fatalf("frozen claims: %+v", frozen)
	}
	target := ProjectInboxTarget{RootID: receipt.RootID, ProjectID: receipt.ProjectID, SessionKey: receipt.SessionKey, TaskID: receipt.TaskID, BindingVersion: receipt.BindingVersion}
	if _, _, err := f.store.ProjectInbox().Consume(context.Background(), ProjectInboxConsume{RequestID: receipt.RequestID, TurnID: "project-turn", Target: target}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.ProjectInbox().ConfirmProcessed(context.Background(), ProjectInboxProcessRequest{RequestID: receipt.RequestID, Evidence: "handled"}); err != nil {
		t.Fatal(err)
	}
	decision := f.router.coordinateEventCutoverGate(context.Background(), f.root.ID, ev)
	if decision.action != coordinateCutoverOwnedByProject {
		t.Fatalf("frozen recovery: %+v", decision)
	}
	decision = f.router.coordinateEventCutoverGate(context.Background(), f.root.ID, ev)
	if decision.action != coordinateCutoverOwnedByProject {
		t.Fatalf("replay: %+v", decision)
	}
}

func TestCoordinateLegacyEventRemainsRecoverable(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	user := f.addUserActivity(t, "uact-legacy-hold")
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventTurnSettled, TurnID: "legacy-hold", UserActivityID: user})
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	got := f.eventByID(t, "task-1", ev.ID)
	if got.Status != RouterEventPending || !strings.HasPrefix(got.LastError, routerCutoverHoldPrefix) || f.modelCalls() != 0 {
		t.Fatalf("legacy event must remain recoverable: %+v calls=%d", got, f.modelCalls())
	}
}

func TestProjectInstructionForwardRetainsUserOriginAndQueue(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ctx := context.Background()
	msg, _, err := f.store.MessageQueue().Enqueue(ctx, QueuedMessage{ID: "user-msg-1", RootID: f.root.ID, TaskID: "task-1", TargetKind: MessageTargetRouter, State: MessageStateQueued, Body: "please investigate", PayloadJSON: `{}`, IdempotencyKey: "task-message:test"})
	if err != nil {
		t.Fatal(err)
	}
	trigger := RouterTrigger{RootID: f.root.ID, UserMessage: &RouterUserMessage{ID: msg.ID, Body: msg.Body}}
	f.router.runRouterTurn("task-1", trigger)
	var id, origin, body, source string
	if err := f.store.db.QueryRowContext(ctx, `SELECT id,origin,body,source FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+msg.ID).Scan(&id, &origin, &body, &source); err != nil {
		t.Fatal(err)
	}
	if origin != ProjectDialogOriginUser || body != msg.Body || source != "task:task-1" {
		t.Fatalf("wrong user message: %s %q %s", origin, body, source)
	}
	if _, err := f.store.MessageQueue().GetMessage(ctx, msg.ID); err != nil {
		t.Fatal(err)
	}
	receipt, err := f.store.ProjectInbox().GetReceipt(ctx, projectDialogInboxRequestID(id))
	if err != nil {
		t.Fatal(err)
	}
	frozen := f.freeze(2)
	if frozen.UnresolvedClaims != 1 {
		t.Fatalf("frozen instruction claims: %+v", frozen)
	}
	target := ProjectInboxTarget{RootID: receipt.RootID, ProjectID: receipt.ProjectID, SessionKey: receipt.SessionKey, TaskID: receipt.TaskID, BindingVersion: receipt.BindingVersion}
	if _, _, err := f.store.ProjectInbox().Consume(ctx, ProjectInboxConsume{RequestID: receipt.RequestID, TurnID: "project-turn", Target: target}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.ProjectInbox().ConfirmProcessed(ctx, ProjectInboxProcessRequest{RequestID: receipt.RequestID, Evidence: "handled"}); err != nil {
		t.Fatal(err)
	}
	f.router.runRouterTurn("task-1", trigger)
	if _, err := f.store.MessageQueue().GetMessage(ctx, msg.ID); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("message still pending: %v", err)
	}
}

func TestProjectInstructionWaitsForAssignment(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	ctx := context.Background()
	msg, _, err := f.store.MessageQueue().Enqueue(ctx, QueuedMessage{ID: "wait-message", RootID: f.root.ID, TaskID: "task-1", TargetKind: MessageTargetRouter, State: MessageStateQueued, Body: "continue", PayloadJSON: `{}`, IdempotencyKey: "task-message:wait"})
	if err != nil {
		t.Fatal(err)
	}
	trigger := RouterTrigger{RootID: f.root.ID, UserMessage: &RouterUserMessage{ID: msg.ID, Body: msg.Body}}
	f.router.runRouterTurn("task-1", trigger)
	if _, err := f.store.MessageQueue().GetMessage(ctx, msg.ID); err != nil {
		t.Fatal(err)
	}
	if f.modelCalls() != 0 {
		t.Fatal("legacy model called")
	}
	f.switchToProjectWithEvidence()
	f.router.runRouterTurn("task-1", trigger)
	var origin string
	if err := f.store.db.QueryRowContext(ctx, `SELECT origin FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+msg.ID).Scan(&origin); err != nil || origin != ProjectDialogOriginUser {
		t.Fatalf("recovered origin=%q err=%v", origin, err)
	}
}

func TestProjectInstructionDoesNotPromoteWorkerToUser(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ctx := context.Background()
	msg, _, err := f.store.MessageQueue().Enqueue(ctx, QueuedMessage{ID: "worker-msg", RootID: f.root.ID, TaskID: "task-1", TargetKind: MessageTargetRouter, State: MessageStateQueued, Body: "worker observation", PayloadJSON: `{"origin":"worker"}`, IdempotencyKey: "task-message:worker"})
	if err != nil {
		t.Fatal(err)
	}
	f.router.runRouterTurn("task-1", RouterTrigger{RootID: f.root.ID, UserMessage: &RouterUserMessage{ID: msg.ID}})
	var n int
	if err := f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_dialog_messages WHERE client_message_id=? AND origin=?`, "task-instruction:"+msg.ID, ProjectDialogOriginUser).Scan(&n); err != nil || n != 0 {
		t.Fatalf("worker promoted to user: count=%d err=%v", n, err)
	}
	if _, err := f.store.MessageQueue().GetMessage(ctx, msg.ID); err != nil {
		t.Fatal(err)
	}
	receipt, err := f.store.ProjectInbox().GetReceipt(ctx, "task-instruction:"+msg.ID)
	if err != nil || receipt.State != ProjectInboxReceived {
		t.Fatalf("worker event receipt: %+v err=%v", receipt, err)
	}
}

func TestCoordinateEventWaitsForRegistrationRenewal(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	state := f.switchToProjectWithEvidence()
	ctx := context.Background()
	if _, err := f.svc.ProjectPilotRevoke(ctx, f.root.ID, "task-1", state.Generation); err != nil {
		t.Fatal(err)
	}
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventWorkerRequest, RunID: "run-1", TurnID: "request-1", InstanceKey: "req-1"})
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	got := f.eventByID(t, "task-1", ev.ID)
	if got.Status != RouterEventPending || !strings.HasPrefix(got.LastError, routerCutoverHoldPrefix) {
		t.Fatalf("unregistered event: %+v", got)
	}
	if _, err := f.store.ProjectInbox().GetReceipt(ctx, "router-event:"+ev.ID); !errors.Is(err, ErrProjectInboxNotFound) {
		t.Fatalf("unregistered receipt: %v", err)
	}
	if _, err := f.svc.ProjectPilotRegister(ctx, f.root.ID, "task-1", state.Generation, "test", time.Hour); err != nil {
		t.Fatal(err)
	}
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	if _, err := f.store.ProjectInbox().GetReceipt(ctx, "router-event:"+ev.ID); err != nil {
		t.Fatal(err)
	}
}

func TestCoordinateStaleScheduledCheckDoesNotForward(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventScheduledCheck, TurnID: "old-check", PayloadJSON: `{"cutover_generation":1,"due":1}`})
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	got := f.eventByID(t, "task-1", ev.ID)
	if got.Status != RouterEventPending || !strings.HasPrefix(got.LastError, routerCutoverHoldPrefix) || f.modelCalls() != 0 {
		t.Fatalf("stale scheduled check: %+v", got)
	}
	if _, err := f.store.ProjectInbox().GetReceipt(context.Background(), "router-event:"+ev.ID); !errors.Is(err, ErrProjectInboxNotFound) {
		t.Fatalf("stale check receipt: %v", err)
	}
}

func TestProjectInstructionConcurrentForwardIsIdempotent(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ctx := context.Background()
	msg, _, err := f.store.MessageQueue().Enqueue(ctx, QueuedMessage{ID: "race-message", RootID: f.root.ID, TaskID: "task-1", TargetKind: MessageTargetRouter, State: MessageStateQueued, Body: "race", PayloadJSON: `{}`, IdempotencyKey: "task-message:race"})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { done <- f.router.forwardOneProjectInstruction(ctx, f.store, msg) }()
	}
	<-done
	<-done
	// A replay also recovers a contender that observed a transient SQLite lock.
	_ = f.router.forwardOneProjectInstruction(ctx, f.store, msg)
	var count int
	if err := f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+msg.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("messages=%d err=%v", count, err)
	}
	if _, err := f.store.MessageQueue().GetMessage(ctx, msg.ID); err != nil {
		t.Fatal(err)
	}
}

func TestCoordinateScheduledClaimSettlesAfterTaskEnds(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ctx := context.Background()
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventScheduledCheck, TurnID: "scheduled-live", PayloadJSON: `{"cutover_generation":2,"due":1}`})
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	receipt, err := f.store.ProjectInbox().GetReceipt(ctx, "router-event:"+ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.setTaskStatus(t, "task-1", StatusSuccess)
	target := ProjectInboxTarget{RootID: receipt.RootID, ProjectID: receipt.ProjectID, SessionKey: receipt.SessionKey, TaskID: receipt.TaskID, BindingVersion: receipt.BindingVersion}
	if _, _, err := f.store.ProjectInbox().Consume(ctx, ProjectInboxConsume{RequestID: receipt.RequestID, TurnID: "project-turn", Target: target}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.ProjectInbox().ConfirmProcessed(ctx, ProjectInboxProcessRequest{RequestID: receipt.RequestID, Evidence: "handled"}); err != nil {
		t.Fatal(err)
	}
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	got := f.eventByID(t, "task-1", ev.ID)
	if got.Status != RouterEventSkipped || f.modelCalls() != 0 {
		t.Fatalf("settled schedule: %+v", got)
	}
	state, err := f.store.ProjectCutover().ResolveTask(ctx, f.root.ID, "task-1")
	if err != nil || state.UnresolvedClaims != 0 {
		t.Fatalf("claims %+v err=%v", state, err)
	}
}

func TestRetiredTaskRouterIgnoresLegacyModeSwitch(t *testing.T) {
	for _, mode := range []RouterMode{RouterModeShadow, RouterModeRoute, RouterModeCoordinate} {
		t.Run(string(mode), func(t *testing.T) {
			f := newCoordinateCutoverFixture(t, mode)
			ctx := context.Background()
			msg, _, err := f.store.MessageQueue().Enqueue(ctx, QueuedMessage{ID: "mode-message", RootID: f.root.ID, TaskID: "task-1", TargetKind: MessageTargetRouter, State: MessageStateQueued, Body: "continue", PayloadJSON: `{}`, IdempotencyKey: "task-message:mode"})
			if err != nil {
				t.Fatal(err)
			}
			f.router.runRouterTurn("task-1", RouterTrigger{RootID: f.root.ID, Mode: mode, UserMessage: &RouterUserMessage{ID: msg.ID}})
			if f.modelCalls() != 0 {
				t.Fatalf("legacy mode %s ran the model", mode)
			}
			if _, err := f.store.MessageQueue().GetMessage(ctx, msg.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRetiredTaskRouterTerminalHeartbeatDoesNotRun(t *testing.T) {
	for _, owned := range []bool{false, true} {
		t.Run(fmt.Sprintf("project_owned=%t", owned), func(t *testing.T) {
			f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
			if owned {
				f.switchToProjectWithEvidence()
			}
			f.setTaskStatus(t, "task-1", StatusSuccess)
			ev := f.addEvent(t, RouterEvent{Kind: RouterEventTurnHeartbeat, TurnID: "terminal-heartbeat"})
			f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
			if f.modelCalls() != 0 {
				t.Fatal("terminal heartbeat invoked task router")
			}
		})
	}
}

func TestRunNowReceiptDoesNotDispatchBeforeProjectReceipt(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ctx := context.Background()
	if err := ensureProjectDialogSchema(ctx, f.store.db); err != nil {
		t.Fatal(err)
	}
	msg, _, err := f.store.MessageQueue().Enqueue(ctx, QueuedMessage{ID: "deferred-project-message", RootID: f.root.ID, TaskID: "task-1", TargetKind: MessageTargetRouter, State: MessageStateQueued, Body: "start when approved", PayloadJSON: `{"deferred":true}`, IdempotencyKey: "task-message:deferred-project"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := f.svc.RunNowWithReceipt(ctx, MoveInput{RootID: f.root.ID, TaskID: "task-1"})
	if id != "" || !errors.Is(err, ErrProjectInstructionPending) {
		t.Fatalf("receipt=%q err=%v", id, err)
	}
	retained, err := f.store.MessageQueue().GetMessage(ctx, msg.ID)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := decodeTaskMessagePayload(retained.PayloadJSON)
	if err != nil || !payload.Deferred {
		t.Fatalf("deferred=%t err=%v", payload.Deferred, err)
	}
	var count int
	if err := f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+msg.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("unexpected dispatch count=%d err=%v", count, err)
	}
}

func TestArchivedTaskInstructionRemainsQueued(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ctx := context.Background()
	msg, _, err := f.store.MessageQueue().Enqueue(ctx, QueuedMessage{ID: "archived-message", RootID: f.root.ID, TaskID: "task-1", TargetKind: MessageTargetRouter, State: MessageStateQueued, Body: "late", PayloadJSON: `{}`, IdempotencyKey: "task-message:archived"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE tasks SET archived_at=? WHERE id=?`, time.Now().UTC().Format(time.RFC3339Nano), "task-1"); err != nil {
		t.Fatal(err)
	}
	if err := f.router.forwardOneProjectInstruction(ctx, f.store, msg); !errors.Is(err, ErrTaskClosed) {
		t.Fatalf("archived task error=%v", err)
	}
	if _, err := f.store.MessageQueue().GetMessage(ctx, msg.ID); err != nil {
		t.Fatal(err)
	}
}

func TestProjectEventsWithoutLegacyCoordinator(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeRoute)
	ctx := t.Context()
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventTurnSettled, TurnID: "project-only", RunID: "run-1"})
	consume := func(want int) {
		t.Helper()
		result, err := f.router.ConsumeRouterEvents(ctx, time.Now())
		if err != nil || result.Enqueued != want {
			t.Fatalf("enqueued=%d want=%d err=%v", result.Enqueued, want, err)
		}
		waitRouterLaneIdle(t, f.router, "task-1", false)
	}
	consume(0)
	f.switchToProjectWithEvidence()
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeOff})
	f.svc.SetRouterAgent(nil)
	consume(1)
	receipt, err := f.store.ProjectInbox().GetReceipt(ctx, "router-event:"+ev.ID)
	if err != nil || receipt.State != ProjectInboxReceived || f.modelCalls() != 0 {
		t.Fatalf("receipt=%+v err=%v legacy=%d", receipt, err, f.modelCalls())
	}
}

func TestManagedChatInstructionReachesProjectMain(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	ctx := t.Context()
	const body = "修正报告，不重跑实验"
	msg, _, err := f.store.MessageQueue().Enqueue(ctx, QueuedMessage{ID: "msg-relayed", RootID: f.root.ID, TaskID: "task-1", TargetKind: MessageTargetRouter, State: MessageStateQueued, Body: body, PayloadJSON: `{"source":"managed-chat"}`, IdempotencyKey: "clientmsg:peer:test"})
	if err != nil {
		t.Fatal(err)
	}
	trigger := RouterTrigger{RootID: f.root.ID, UserMessage: &RouterUserMessage{ID: msg.ID, Body: msg.Body}}
	for range 2 {
		f.router.runRouterTurn("task-1", trigger)
	}
	var m ProjectDialogMessage
	err = f.store.db.QueryRowContext(ctx, `SELECT root_id,context_key,origin,body,source,timeline,client_message_id FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+msg.ID).Scan(&m.RootID, &m.ContextKey, &m.Origin, &m.Body, &m.Source, &m.Timeline, &m.ClientMessageID)
	if err != nil || m.ContextKey != ProjectMainContextKey || m.Body != body || m.Source != "task:task-1" || !strings.Contains(projectInstructionSelectionHint(ctx, f.store, m), "普通会话转交") {
		t.Fatalf("project message %+v err=%v", m, err)
	}
}
