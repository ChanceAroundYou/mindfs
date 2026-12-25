package kanban

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLCProjectTaskEvent(t *testing.T) {
	t.Run("duplicate_concurrent_and_conflict", func(t *testing.T) {
		ctx := context.Background()
		f := newLCTaskEventFixture(t, "proj_task_event_dup")
		binding := f.ensureBinding(t, f.ref)
		ev := TaskWakeEvent{TaskID: "task_a", RunID: "run_a", Reason: "success", Number: 7}
		batch := lcTaskEventBatch(f.root, "wake-dup", ev)
		if _, _, err := f.postEvent(t, ctx, binding,
			lcTaskEventBatch(f.root, "", ev)); !errors.Is(err, ErrProjectInboxInvalid) {
			t.Fatalf("empty request id err = %v", err)
		}
		if _, _, err := f.postEvent(t, ctx, binding,
			lcTaskEventBatch(f.root, "wake-empty")); !errors.Is(err, ErrProjectInboxInvalid) {
			t.Fatalf("empty events err = %v", err)
		}
		if _, _, err := f.postEvent(t, ctx, binding,
			lcTaskEventBatch("other-root", "wake-root", ev)); !errors.Is(err, ErrProjectInboxTargetMismatch) {
			t.Fatalf("different root err = %v", err)
		}
		g := binding
		g.OwnerID = "other-owner"
		if _, _, err := f.postEvent(t, ctx, g, batch); !errors.Is(err, ErrProjectInboxTargetMismatch) {
			t.Fatalf("wrong owner err = %v", err)
		}
		var wg sync.WaitGroup
		ids := make(chan string, 6)
		created := atomic.Int64{}
		errs := make(chan error, 6)
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				msg, isNew, err := f.postEvent(t, context.Background(), binding, batch)
				if err != nil {
					errs <- err
					return
				}
				if isNew {
					created.Add(1)
				}
				ids <- msg.ID
			}()
		}
		wg.Wait()
		close(errs)
		close(ids)
		for err := range errs {
			t.Fatalf("concurrent post: %v", err)
		}
		var firstID string
		for id := range ids {
			if firstID == "" {
				firstID = id
			}
			if id != firstID {
				t.Fatalf("duplicate request returned ids %q and %q", firstID, id)
			}
		}
		if created.Load() != 1 || firstID == "" {
			t.Fatalf("created=%d id=%q, want exactly one new event", created.Load(), firstID)
		}
		conflict := batch
		conflict.Events = []TaskWakeEvent{{TaskID: "task_a", RunID: "run_a", Reason: "task_failed", Number: 7}}
		if _, _, err := f.postEvent(t, ctx, binding, conflict); !errors.Is(err, ErrProjectInboxConflict) {
			t.Fatalf("same request different payload err = %v, want conflict", err)
		}
		msg, _, err := f.postEvent(t, ctx, binding, batch)
		if err != nil || msg.ID != firstID || msg.Origin != ProjectDialogOriginEvent ||
			!strings.Contains(msg.Body, "task_a") || !strings.Contains(msg.Body, "success") {
			t.Fatalf("stored event = %+v err=%v", msg, err)
		}
		r := f.receipt(t, batch.RequestID)
		if r.State != ProjectInboxReceived || r.RootID != binding.RootID || r.ProjectID != binding.ProjectID ||
			r.SessionKey != binding.SessionKey || r.TaskID != "" || r.BindingVersion != binding.Revision {
			t.Fatalf("received event receipt = %+v", r)
		}
		if pending := lcEventPending(t, f.svc, f.root, binding.ProjectID); len(pending) != 0 {
			t.Fatalf("event created user pending: %+v", pending)
		}
		msgs, err := f.svc.ProjectDialogMessages(ctx, f.root, binding.ProjectID, ProjectMainContextKey)
		if err != nil || len(msgs) != 1 || msgs[0].ID != firstID {
			t.Fatalf("event messages = %+v err=%v", msgs, err)
		}
		cancel, done := lcStartServe(t, f.svc, f.rs, binding)
		waitForCondition(t, func() bool { return f.receipt(t, batch.RequestID).State == ProjectInboxProcessed })
		lcStopServe(t, cancel, done)
		if f.agent.calls.Load() != 1 {
			t.Fatalf("model calls = %d, want 1", f.agent.calls.Load())
		}
		r = f.receipt(t, batch.RequestID)
		if r.TurnID != "dialog:"+firstID || r.ProcessEvidence != "event:"+firstID {
			t.Fatalf("processed event receipt = %+v", r)
		}
		if pending := lcEventPending(t, f.svc, f.root, binding.ProjectID); len(pending) != 0 {
			t.Fatalf("event left user pending: %+v", pending)
		}
	})

	t.Run("restart_delivers_received_event_once", func(t *testing.T) {
		ctx := context.Background()
		f := newLCTaskEventFixture(t, "proj_task_event_restart")
		binding := f.ensureBinding(t, f.ref)
		batch := lcTaskEventBatch(f.root, "wake-restart",
			TaskWakeEvent{TaskID: "task_r", Reason: "review", Number: 2})
		msg, created, err := f.postEvent(t, ctx, binding, batch)
		if err != nil || !created {
			t.Fatalf("post event created=%t err=%v", created, err)
		}
		f.rs.Close()
		if err := f.store(t).Close(); err != nil {
			t.Fatal(err)
		}
		svc := NewService(f.svc.Roots)
		svc.SetRouterConfig(f.svc.RouterConfig())
		svc.SetRouterAgent(f.agent)
		rs := svc.RouterServiceForRoot(f.root)
		t.Cleanup(rs.Close)
		store, err := svc.taskStore(f.root)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.Close() })
		binding, ok, err := svc.ResolveProjectContext(ctx, f.root, f.ref.ProjectID, ProjectMainContextKey)
		if err != nil || !ok {
			t.Fatalf("binding after restart ok=%t err=%v", ok, err)
		}
		cancel, done := lcStartServe(t, svc, rs, binding)
		waitForCondition(t, func() bool {
			r, err := store.ProjectInbox().GetReceipt(ctx, batch.RequestID)
			return err == nil && r.State == ProjectInboxProcessed
		})
		lcStopServe(t, cancel, done)
		r, err := store.ProjectInbox().GetReceipt(ctx, batch.RequestID)
		if err != nil || f.agent.calls.Load() != 1 ||
			r.TurnID != "dialog:"+msg.ID || r.ProcessEvidence != "event:"+msg.ID {
			t.Fatalf("restart receipt = %+v calls=%d err=%v", r, f.agent.calls.Load(), err)
		}
		cancel, done = lcStartServe(t, svc, rs, binding)
		time.Sleep(80 * time.Millisecond)
		if f.agent.calls.Load() != 1 {
			t.Fatalf("processed event replayed after second start: calls=%d", f.agent.calls.Load())
		}
		lcStopServe(t, cancel, done)
	})

	t.Run("failed_turn_consumed_not_retried", func(t *testing.T) {
		ctx := context.Background()
		f := newLCTaskEventFixture(t, "proj_task_event_fail")
		binding := f.ensureBinding(t, f.ref)
		batch := lcTaskEventBatch(f.root, "wake-fail",
			TaskWakeEvent{TaskID: "task_f", Reason: "task_failed", Number: 3})
		msg, _, err := f.postEvent(t, ctx, binding, batch)
		if err != nil {
			t.Fatal(err)
		}
		f.agent.set(func(a *lcTaskEventAgent) { a.fail = errors.New("model connection lost") })
		cancel, done := lcStartServe(t, f.svc, f.rs, binding)
		select {
		case err := <-done:
			if !strings.Contains(err.Error(), "model connection lost") {
				t.Fatalf("dispatcher failure = %v", err)
			}
		case <-time.After(4 * time.Second):
			lcStopServe(t, cancel, done)
			t.Fatal("dispatcher did not report model failure")
		}
		cancel()
		r := f.receipt(t, batch.RequestID)
		if r.State != ProjectInboxConsumed || r.TurnID != "dialog:"+msg.ID ||
			r.ProcessEvidence != "" || f.agent.calls.Load() != 1 {
			t.Fatalf("failed receipt = %+v calls=%d", r, f.agent.calls.Load())
		}
		f.agent.set(func(a *lcTaskEventAgent) { a.fail = nil })
		cancel, done = lcStartServe(t, f.svc, f.rs, binding)
		time.Sleep(80 * time.Millisecond)
		if f.agent.calls.Load() != 1 || f.receipt(t, batch.RequestID).State != ProjectInboxConsumed {
			t.Fatalf("consumed failure re-called: calls=%d", f.agent.calls.Load())
		}
		lcStopServe(t, cancel, done)
	})

	t.Run("rebind_during_turn_blocks_processed_evidence", func(t *testing.T) {
		ctx := context.Background()
		f := newLCTaskEventFixture(t, "proj_task_event_rebind_turn")
		binding := f.ensureBinding(t, f.ref)
		batch := lcTaskEventBatch(f.root, "wake-rebind-turn",
			TaskWakeEvent{TaskID: "task_rt", Reason: "success", Number: 12})
		msg, _, err := f.postEvent(t, ctx, binding, batch)
		if err != nil {
			t.Fatal(err)
		}
		newer := f.ref
		newer.Revision++
		var once sync.Once
		f.agent.set(func(a *lcTaskEventAgent) {
			a.run = func(context.Context, RouterAgentRequest) {
				once.Do(func() {
					if _, err := f.svc.EnsureProjectContext(context.Background(),
						EnsureProjectContextInput{
							RootID: f.root, Ref: newer, ContextKey: ProjectMainContextKey,
						}); err != nil {
						t.Errorf("mid-turn rebind: %v", err)
					}
				})
			}
		})
		cancel, done := lcStartServe(t, f.svc, f.rs, binding)
		select {
		case err := <-done:
			if !errors.Is(err, ErrProjectInboxTargetMismatch) {
				t.Fatalf("dispatcher mid-turn rebind err = %v", err)
			}
		case <-time.After(4 * time.Second):
			lcStopServe(t, cancel, done)
			t.Fatal("dispatcher did not stop after mid-turn rebind")
		}
		cancel()
		r := f.receipt(t, batch.RequestID)
		if r.State != ProjectInboxConsumed || r.TurnID != "dialog:"+msg.ID ||
			r.ProcessEvidence != "" || f.agent.calls.Load() != 1 {
			t.Fatalf("mid-turn rebind receipt = %+v calls=%d", r, f.agent.calls.Load())
		}
		f.ref = newer
		freshBinding := f.resolveBinding(t)
		cancel, done = lcStartServe(t, f.svc, f.rs, freshBinding)
		time.Sleep(80 * time.Millisecond)
		if f.agent.calls.Load() != 1 {
			t.Fatalf("old binding event re-called after rebind: calls=%d", f.agent.calls.Load())
		}
		lcStopServe(t, cancel, done)
	})

	t.Run("revoked_event_not_dispatched_or_consumed", func(t *testing.T) {
		ctx := context.Background()
		f := newLCTaskEventFixture(t, "proj_task_event_revoke")
		binding := f.ensureBinding(t, f.ref)
		batch := lcTaskEventBatch(f.root, "wake-revoked",
			TaskWakeEvent{TaskID: "task_v", Reason: "success", Number: 4})
		msg, _, err := f.postEvent(t, ctx, binding, batch)
		if err != nil {
			t.Fatal(err)
		}
		scope := ProjectInboxScope{RootID: binding.RootID, ProjectID: binding.ProjectID, SessionKey: binding.SessionKey}
		if n, err := f.store(t).ProjectInbox().RevokeScope(ctx, scope, "withdraw"); err != nil || n != 1 {
			t.Fatalf("RevokeScope n=%d err=%v", n, err)
		}
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); !errors.Is(err, ErrProjectInboxRevoked) {
			t.Fatalf("direct run revoked err = %v, want ErrProjectInboxRevoked", err)
		}
		cancel, done := lcStartServe(t, f.svc, f.rs, binding)
		time.Sleep(80 * time.Millisecond)
		if f.agent.calls.Load() != 0 || f.receipt(t, batch.RequestID).State != ProjectInboxRevoked {
			t.Fatalf("revoked event dispatched: calls=%d receipt=%+v",
				f.agent.calls.Load(), f.receipt(t, batch.RequestID))
		}
		lcStopServe(t, cancel, done)
	})

	t.Run("revoked_during_turn_blocks_processed_evidence", func(t *testing.T) {
		ctx := context.Background()
		f := newLCTaskEventFixture(t, "proj_task_event_revoke_turn")
		binding := f.ensureBinding(t, f.ref)
		batch := lcTaskEventBatch(f.root, "wake-revoke-turn",
			TaskWakeEvent{TaskID: "task_vt", Reason: "success", Number: 5})
		msg, _, err := f.postEvent(t, ctx, binding, batch)
		if err != nil {
			t.Fatal(err)
		}
		scope := ProjectInboxScope{RootID: binding.RootID, ProjectID: binding.ProjectID, SessionKey: binding.SessionKey}
		var once sync.Once
		f.agent.set(func(a *lcTaskEventAgent) {
			a.run = func(c context.Context, _ RouterAgentRequest) {
				once.Do(func() {
					if n, err := f.store(t).ProjectInbox().RevokeScope(c, scope, "late revoke"); err != nil || n != 1 {
						t.Errorf("late RevokeScope n=%d err=%v", n, err)
					}
				})
			}
		})
		cancel, done := lcStartServe(t, f.svc, f.rs, binding)
		select {
		case err := <-done:
			if !errors.Is(err, ErrProjectInboxRevoked) {
				t.Fatalf("dispatcher revoke err = %v", err)
			}
		case <-time.After(4 * time.Second):
			lcStopServe(t, cancel, done)
			t.Fatal("dispatcher did not stop after late revoke")
		}
		cancel()
		r := f.receipt(t, batch.RequestID)
		if r.State != ProjectInboxRevoked || r.ProcessEvidence != "" || f.agent.calls.Load() != 1 ||
			r.TurnID != "dialog:"+msg.ID {
			t.Fatalf("late revoke receipt = %+v calls=%d", r, f.agent.calls.Load())
		}
	})

	t.Run("rebind_isolates_old_event", func(t *testing.T) {
		ctx := context.Background()
		f := newLCTaskEventFixture(t, "proj_task_event_rebind")
		binding := f.ensureBinding(t, f.ref)
		oldBatch := lcTaskEventBatch(f.root, "wake-old",
			TaskWakeEvent{TaskID: "task_old", Reason: "success", Number: 6})
		oldMsg, _, err := f.postEvent(t, ctx, binding, oldBatch)
		if err != nil {
			t.Fatal(err)
		}
		newer := f.ref
		newer.Revision++
		if _, err := f.svc.EnsureProjectContext(ctx, EnsureProjectContextInput{
			RootID: f.root, Ref: newer, ContextKey: ProjectMainContextKey,
		}); err != nil {
			t.Fatal(err)
		}
		if err := f.rs.ServeProjectDialog(ctx, binding); !errors.Is(err, ErrProjectInboxTargetMismatch) {
			t.Fatalf("old binding dispatcher err = %v, want target mismatch", err)
		}
		if _, _, err := f.postEvent(t, ctx, binding, oldBatch); !errors.Is(err, ErrProjectInboxTargetMismatch) {
			t.Fatalf("old binding post err = %v", err)
		}
		freshBinding := f.resolveBinding(t)
		if _, _, err := f.postEvent(t, ctx, freshBinding, oldBatch); !errors.Is(err, ErrProjectInboxConflict) {
			t.Fatalf("same request on new binding err = %v, want conflict", err)
		}
		cancel, done := lcStartServe(t, f.svc, f.rs, freshBinding)
		fresh := lcTaskEventBatch(f.root, "wake-new",
			TaskWakeEvent{TaskID: "task_new", Reason: "success", Number: 8})
		freshMsg, created, err := f.postEvent(t, ctx, freshBinding, fresh)
		if err != nil || !created {
			lcStopServe(t, cancel, done)
			t.Fatalf("fresh post created=%t err=%v", created, err)
		}
		waitForCondition(t, func() bool { return f.receipt(t, fresh.RequestID).State == ProjectInboxProcessed })
		lcStopServe(t, cancel, done)
		if f.agent.calls.Load() != 1 || f.receipt(t, oldBatch.RequestID).State != ProjectInboxReceived ||
			f.receipt(t, fresh.RequestID).ProcessEvidence != "event:"+freshMsg.ID {
			t.Fatalf("rebind old=%+v fresh=%+v calls=%d",
				f.receipt(t, oldBatch.RequestID), f.receipt(t, fresh.RequestID), f.agent.calls.Load())
		}
		if oldMsg.ID == freshMsg.ID {
			t.Fatal("rebind reused old message")
		}
	})

	t.Run("user_priority_and_event_isolation", func(t *testing.T) {
		ctx := context.Background()
		f := newLCTaskEventFixture(t, "proj_task_event_isolate")
		binding := f.ensureBinding(t, f.ref)
		plainIn := lcDeltaEvent("普通 POST 事件不触发", "plain-evt", "r-plain", "worker", "other")
		plainIn.RootID, plainIn.Ref = f.root, f.ref
		plain, _, err := f.svc.PostProjectDialogMessage(ctx, plainIn)
		if err != nil {
			t.Fatal(err)
		}
		bgIn := ProjectDialogMessageInput{
			RootID: f.root, Ref: f.ref, ContextKey: ProjectMainContextKey,
			Body: "来源背景不触发", Origin: ProjectDialogOriginSourceBackground,
			Source: "worker", Timeline: "bg", ClientMessageID: "bg-iso",
		}
		bg, _, err := f.svc.PostProjectDialogMessage(ctx, bgIn)
		if err != nil {
			t.Fatal(err)
		}
		batch := lcTaskEventBatch(f.root, "wake-iso",
			TaskWakeEvent{TaskID: "task_iso", Reason: "success", Number: 9})
		evt, created, err := f.postEvent(t, ctx, binding, batch)
		if err != nil || !created {
			t.Fatalf("event created=%t err=%v", created, err)
		}
		user := f.postUser(t, "user-iso", "用户原文优先")
		pending := lcEventPending(t, f.svc, f.root, binding.ProjectID)
		if len(pending) != 1 || pending[0].MessageID != user.ID {
			t.Fatalf("pending after event+user = %+v", pending)
		}
		turns := make(chan string, 4)
		f.agent.set(func(a *lcTaskEventAgent) {
			a.run = func(c context.Context, _ RouterAgentRequest) {
				if turn, ok := ProjectContextTurnFromContext(c); ok {
					turns <- turn.TurnID
				}
			}
			a.blank = false
		})
		cancel, done := lcStartServe(t, f.svc, f.rs, binding)
		waitForCondition(t, func() bool {
			return f.receipt(t, projectDialogInboxRequestID(user.ID)).State == ProjectInboxProcessed &&
				f.receipt(t, batch.RequestID).State == ProjectInboxProcessed
		})
		lcStopServe(t, cancel, done)
		first, second := <-turns, <-turns
		if first != "dialog:"+user.ID || second != "dialog:"+evt.ID {
			t.Fatalf("turn order = %q, %q; want user %s then event %s", first, second, user.ID, evt.ID)
		}
		if f.agent.calls.Load() != 2 {
			t.Fatalf("model calls = %d, want only user+internal event", f.agent.calls.Load())
		}
		if pending := lcEventPending(t, f.svc, f.root, binding.ProjectID); len(pending) != 0 {
			t.Fatalf("pending after event isolation = %+v", pending)
		}
		for _, id := range []string{plain.ID, bg.ID} {
			if _, err := f.store(t).ProjectInbox().GetReceipt(ctx, projectDialogInboxRequestID(id)); !errors.Is(err, ErrProjectInboxNotFound) {
				t.Fatalf("ordinary message %s got receipt: %v", id, err)
			}
		}
		if _, err := f.svc.ProjectDialogResult(ctx, binding, evt.ID); !errors.Is(err, ErrProjectDialogResultNotFound) {
			t.Fatalf("event has user result: %v", err)
		}
		res, err := f.svc.ProjectDialogResult(ctx, binding, user.ID)
		if err != nil || res.State != ProjectInboxProcessed || res.MessageID != user.ID || res.Body == "" {
			t.Fatalf("user result = %+v err=%v", res, err)
		}
	})

	t.Run("empty_reply_silent", func(t *testing.T) {
		ctx := context.Background()
		f := newLCTaskEventFixture(t, "proj_task_event_blank")
		binding := f.ensureBinding(t, f.ref)
		f.agent.set(func(a *lcTaskEventAgent) { a.blank = true })
		first := lcTaskEventBatch(f.root, "wake-blank-1",
			TaskWakeEvent{TaskID: "task_b1", Reason: "success", Number: 10})
		second := lcTaskEventBatch(f.root, "wake-blank-2",
			TaskWakeEvent{TaskID: "task_b2", Reason: "success", Number: 11})
		m1, _, err := f.postEvent(t, ctx, binding, first)
		if err != nil {
			t.Fatal(err)
		}
		cancel, done := lcStartServe(t, f.svc, f.rs, binding)
		waitForCondition(t, func() bool { return f.receipt(t, first.RequestID).State == ProjectInboxProcessed })
		m2, _, err := f.postEvent(t, ctx, binding, second)
		if err != nil {
			t.Fatal(err)
		}
		waitForCondition(t, func() bool { return f.receipt(t, second.RequestID).State == ProjectInboxProcessed })
		select {
		case err := <-done:
			t.Fatalf("empty reply stopped dispatcher: %v", err)
		default:
		}
		lcStopServe(t, cancel, done)
		for _, tc := range []struct {
			req string
			id  string
		}{{first.RequestID, m1.ID}, {second.RequestID, m2.ID}} {
			r := f.receipt(t, tc.req)
			if r.State != ProjectInboxProcessed || r.ProcessEvidence != "event:"+tc.id {
				t.Fatalf("blank reply receipt = %+v", r)
			}
		}
		if f.agent.calls.Load() != 2 {
			t.Fatalf("blank reply calls = %d, want 2", f.agent.calls.Load())
		}
		if pending := lcEventPending(t, f.svc, f.root, binding.ProjectID); len(pending) != 0 {
			t.Fatalf("blank reply created pending: %+v", pending)
		}
		store := f.store(t)
		ledger := routerReplyLedgerForDB(store.db)
		scope := projectDialogScopeKey(binding.ProjectID, ProjectMainContextKey)
		if _, found, err := ledger.FindReply(ctx, f.root, scope, "event:"+m1.ID); err != nil || found {
			t.Fatalf("event wrote user reply found=%t err=%v", found, err)
		}
	})
}
