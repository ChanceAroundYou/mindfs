package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestLCProjectDialogConsumeEdgeCases covers same-text new ids, event turns,
// stale/revoked/missing receipts and serialized concurrent calls.
func TestLCProjectDialogConsumeEdgeCases(t *testing.T) {
	t.Run("same_text_new_id_each_consumed_once", func(t *testing.T) {
		ctx := context.Background()
		f := newLCDeltaFixture(t, "proj_consume_same_text")
		first := f.post(t, lcDeltaUser("同样正文", "same-a", "r-same-a", "main"))
		second := f.post(t, lcDeltaUser("同样正文", "same-b", "r-same-b", "main"))
		if first.ID == second.ID || first.Body != second.Body {
			t.Fatalf("fixture messages first=%+v second=%+v", first, second)
		}
		f.run(t, first)
		f.run(t, second)
		store, err := f.svc.taskStore(f.root)
		if err != nil {
			t.Fatal(err)
		}
		for _, msg := range []ProjectDialogMessage{first, second} {
			requestID := projectDialogInboxRequestID(msg.ID)
			receipt, err := store.ProjectInbox().GetReceipt(ctx, requestID)
			if err != nil || receipt.State != ProjectInboxProcessed ||
				receipt.TurnID != requestID || receipt.SessionKey == "" {
				t.Fatalf("receipt for %s = %+v err=%v", msg.ID, receipt, err)
			}
		}
	})

	t.Run("event_turn_compatible", func(t *testing.T) {
		ctx := context.Background()
		f := newLCConsumeFixture(t, "proj_consume_event", false)
		evt := f.post(t, ProjectDialogMessageInput{
			Body: "构建完成", Origin: ProjectDialogOriginEvent, Source: "ci",
			Timeline: "task-build", ClientMessageID: "evt-1",
		})
		for i := 0; i < 2; i++ {
			if _, err := f.svc.RunProjectDialogTurn(ctx, evt, 0); err != nil {
				t.Fatalf("event run %d: %v", i+1, err)
			}
		}
		if got := f.agent.calls.Load(); got != 2 {
			t.Fatalf("event model calls = %d, want 2", got)
		}
		if _, err := f.store(t).ProjectInbox().GetReceipt(ctx,
			projectDialogInboxRequestID(evt.ID)); !errors.Is(err, ErrProjectInboxNotFound) {
			t.Fatalf("event receipt err = %v, want ErrProjectInboxNotFound", err)
		}
	})

	t.Run("stale_target_rejected", func(t *testing.T) {
		ctx := context.Background()
		f := newLCConsumeFixture(t, "proj_consume_stale", false)
		msg := f.post(t, ProjectDialogMessageInput{
			Body: "旧目标", Source: "desktop", ClientMessageID: "stale-1", ReplyID: "reply-stale",
		})
		store := f.store(t)
		if _, err := store.db.ExecContext(ctx, `
UPDATE project_contexts SET revision = 2
WHERE root_id = ? AND project_id = ? AND context_key = ?`,
			f.root, f.ref.ProjectID, ProjectMainContextKey); err != nil {
			t.Fatalf("bump revision: %v", err)
		}
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); !errors.Is(err, ErrProjectInboxTargetMismatch) {
			t.Fatalf("stale target err = %v, want ErrProjectInboxTargetMismatch", err)
		}
		if f.agent.calls.Load() != 0 {
			t.Fatalf("stale target called model %d times, want 0", f.agent.calls.Load())
		}
		if receipt := f.getReceipt(t, ctx, msg.ID); receipt.State != ProjectInboxReceived ||
			receipt.BindingVersion != f.ref.Revision {
			t.Fatalf("stale target changed receipt: %+v", receipt)
		}
	})

	t.Run("revoked_receipt_rejected", func(t *testing.T) {
		ctx := context.Background()
		f := newLCConsumeFixture(t, "proj_consume_revoked", false)
		msg := f.post(t, ProjectDialogMessageInput{
			Body: "已撤权", Source: "desktop", ClientMessageID: "revoke-1", ReplyID: "reply-revoke",
		})
		store := f.store(t)
		scope := ProjectInboxScope{
			RootID: f.root, ProjectID: f.ref.ProjectID,
			SessionKey: RouterSessionKeyForProjectContext(f.ref.ProjectID, ProjectMainContextKey),
		}
		if affected, err := store.ProjectInbox().RevokeScope(ctx, scope, "test revoke"); err != nil || affected != 1 {
			t.Fatalf("RevokeScope affected=%d err=%v", affected, err)
		}
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); !errors.Is(err, ErrProjectInboxRevoked) {
			t.Fatalf("revoked receipt err = %v, want ErrProjectInboxRevoked", err)
		}
		if f.agent.calls.Load() != 0 {
			t.Fatalf("revoked receipt called model %d times, want 0", f.agent.calls.Load())
		}
		if receipt := f.getReceipt(t, ctx, msg.ID); receipt.State != ProjectInboxRevoked {
			t.Fatalf("receipt after revoked run = %+v", receipt)
		}
	})

	t.Run("missing_receipt_rejected", func(t *testing.T) {
		ctx := context.Background()
		f := newLCConsumeFixture(t, "proj_consume_missing", false)
		msg := f.post(t, ProjectDialogMessageInput{
			Body: "无收据", Source: "desktop", ClientMessageID: "missing-1", ReplyID: "reply-missing",
		})
		store := f.store(t)
		if _, err := store.db.ExecContext(ctx,
			`DELETE FROM project_inbox_messages WHERE request_id = ?`,
			projectDialogInboxRequestID(msg.ID)); err != nil {
			t.Fatalf("delete receipt: %v", err)
		}
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); !errors.Is(err, ErrProjectInboxNotFound) {
			t.Fatalf("missing receipt err = %v, want ErrProjectInboxNotFound", err)
		}
		if f.agent.calls.Load() != 0 {
			t.Fatalf("missing receipt called model %d times, want 0", f.agent.calls.Load())
		}
	})

	t.Run("concurrent_same_message_single_model_call", func(t *testing.T) {
		ctx := context.Background()
		f := newLCConsumeFixture(t, "proj_consume_race", true)
		msg := f.post(t, ProjectDialogMessageInput{
			Body: "并发只调用一次", Source: "desktop", ClientMessageID: "race-1", ReplyID: "reply-race",
		})
		store := f.store(t)
		requestID := projectDialogInboxRequestID(msg.ID)
		var inspected int
		f.agent.inspect = func(c context.Context, _ RouterAgentRequest) {
			receipt, err := store.ProjectInbox().GetReceipt(c, requestID)
			if err != nil {
				t.Errorf("receipt inside concurrent model call: %v", err)
				return
			}
			if receipt.State != ProjectInboxConsumed || receipt.TurnID != requestID {
				t.Errorf("receipt before concurrent model call = %+v", receipt)
			}
			inspected++
		}
		first := make(chan lcRunOutcome, 1)
		go func() {
			res, err := f.svc.RunProjectDialogTurn(ctx, msg, 5*time.Second)
			first <- lcRunOutcome{res: res, err: err}
		}()
		f.agent.waitStart(t, ProjectMainContextKey)
		if got := f.agent.calls.Load(); got != 1 {
			t.Fatalf("first concurrent call model count = %d, want 1", got)
		}
		second := make(chan lcRunOutcome, 1)
		go func() {
			res, err := f.svc.RunProjectDialogTurn(ctx, msg, 5*time.Second)
			second <- lcRunOutcome{res: res, err: err}
		}()
		select {
		case out := <-second:
			t.Fatalf("second call completed before first turn released: %+v", out)
		case <-time.After(150 * time.Millisecond):
		}
		if got := f.agent.calls.Load(); got != 1 {
			t.Fatalf("concurrent model count while first active = %d, want 1", got)
		}
		f.agent.releaseChannel(ProjectMainContextKey) <- struct{}{}
		if out := lcWaitOutcome(t, first); out.err != nil {
			t.Fatalf("first concurrent run: %v", out.err)
		}
		out := lcWaitOutcome(t, second)
		if !errors.Is(out.err, ErrProjectDialogAlreadyConsumed) {
			t.Fatalf("second concurrent err = %v, want ErrProjectDialogAlreadyConsumed", out.err)
		}
		if got := f.agent.calls.Load(); got != 1 {
			t.Fatalf("concurrent model count = %d, want 1", got)
		}
		if inspected != 1 {
			t.Fatalf("inspected model calls = %d, want 1", inspected)
		}
		if receipt := f.getReceipt(t, ctx, msg.ID); receipt.State != ProjectInboxProcessed ||
			receipt.TurnID != requestID {
			t.Fatalf("receipt after concurrent calls = %+v", receipt)
		}
	})
}

func lcWaitOutcome(t *testing.T, ch <-chan lcRunOutcome) lcRunOutcome {
	t.Helper()
	select {
	case out := <-ch:
		return out
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for project dialog turn")
		return lcRunOutcome{}
	}
}
