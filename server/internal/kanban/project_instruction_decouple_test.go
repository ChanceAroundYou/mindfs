package kanban

import (
	"context"
	"errors"
	"testing"
)

func TestProjectInstructionWithoutLegacyRouterConfig(t *testing.T) {
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeOff})
	f.svc.SetRouterAgent(nil)
	activity, err := f.svc.ActivityServiceForRoot(f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if activity.router == nil {
		t.Fatal("project forwarding unavailable with legacy router off")
	}
	defer activity.router.Close()
	ctx := context.Background()
	msg, _, err := activity.PostTaskMessage(ctx, TaskMessageInput{RootID: f.root.ID, TaskID: "task-1", Body: "keep this request", ClientMessageID: "decouple"})
	if err != nil {
		t.Fatal(err)
	}
	waitRouterLaneIdle(t, activity.router, "task-1", false)
	if _, err := f.store.MessageQueue().GetMessage(ctx, msg.ID); err != nil {
		t.Fatal(err)
	}
	f.switchToProjectWithEvidence()
	if err := activity.router.recoverRouterMessages(ctx); err != nil {
		t.Fatal(err)
	}
	waitRouterLaneIdle(t, activity.router, "task-1", false)
	var body string
	if err := f.store.db.QueryRowContext(ctx, `SELECT body FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+msg.ID).Scan(&body); err != nil || body != msg.Body {
		t.Fatalf("recovered body=%q err=%v", body, err)
	}
	fresh, _, err := activity.PostTaskMessage(ctx, TaskMessageInput{RootID: f.root.ID, TaskID: "task-1", Body: "new request", ClientMessageID: "decouple-fresh"})
	if err != nil {
		t.Fatal(err)
	}
	waitRouterLaneIdle(t, activity.router, "task-1", false)
	if err := f.store.db.QueryRowContext(ctx, `SELECT body FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+fresh.ID).Scan(&body); err != nil || body != fresh.Body {
		t.Fatalf("fresh body=%q err=%v", body, err)
	}
	var dialogID string
	if err := f.store.db.QueryRowContext(ctx, `SELECT id FROM project_dialog_messages WHERE client_message_id=?`, "task-instruction:"+msg.ID).Scan(&dialogID); err != nil {
		t.Fatal(err)
	}
	receipt, err := f.store.ProjectInbox().GetReceipt(ctx, projectDialogInboxRequestID(dialogID))
	if err != nil {
		t.Fatal(err)
	}
	f.freeze(2)
	target := ProjectInboxTarget{RootID: receipt.RootID, ProjectID: receipt.ProjectID, SessionKey: receipt.SessionKey, TaskID: receipt.TaskID, BindingVersion: receipt.BindingVersion}
	if _, _, err := f.store.ProjectInbox().Consume(ctx, ProjectInboxConsume{RequestID: receipt.RequestID, TurnID: "processed", Target: target}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.ProjectInbox().ConfirmProcessed(ctx, ProjectInboxProcessRequest{RequestID: receipt.RequestID, Evidence: "handled"}); err != nil {
		t.Fatal(err)
	}
	if err := activity.router.recoverRouterMessages(ctx); err != nil {
		t.Fatal(err)
	}
	waitRouterLaneIdle(t, activity.router, "task-1", false)
	if _, err := f.store.MessageQueue().GetMessage(ctx, msg.ID); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("frozen receipt not settled: %v", err)
	}
	if f.modelCalls() != 0 {
		t.Fatal("legacy model called")
	}
}
