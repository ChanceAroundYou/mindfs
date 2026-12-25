package kanban

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// lcConsumeAgent wraps the shared projectRequestProbe fixture and counts real
// model invocations; fail simulates an agent failure after receipt consumption.
type lcConsumeAgent struct {
	*projectRequestProbe
	calls atomic.Int64
	mu    sync.Mutex
	fail  error
}

func (a *lcConsumeAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.calls.Add(1)
	a.mu.Lock()
	fail := a.fail
	a.mu.Unlock()
	if fail != nil {
		return RouterAgentResult{}, fail
	}
	return a.projectRequestProbe.RunRouterTurn(ctx, req)
}

func (a *lcConsumeAgent) setFail(err error) {
	a.mu.Lock()
	a.fail = err
	a.mu.Unlock()
}

type lcConsumeFixture struct {
	svc   *Service
	rs    *RouterService
	root  string
	ref   projectref.ProjectRef
	agent *lcConsumeAgent
}

func newLCConsumeFixture(t *testing.T, projectID string, barrier bool) *lcConsumeFixture {
	t.Helper()
	probe := &projectRequestProbe{lcContextAgent: newLCContextAgent(barrier)}
	probe.inspect = func(context.Context, RouterAgentRequest) {}
	agent := &lcConsumeAgent{projectRequestProbe: probe}
	svc, rs, rootID := newLCService(t, agent)
	return &lcConsumeFixture{
		svc: svc, rs: rs, root: rootID, agent: agent,
		ref: lcRef(rootID, projectID, "ri-consume"),
	}
}

func (f *lcConsumeFixture) postInput(t *testing.T, in ProjectDialogMessageInput) (ProjectDialogMessage, bool) {
	t.Helper()
	in.RootID, in.Ref = f.root, f.ref
	msg, queued, err := f.svc.PostProjectDialogMessage(context.Background(), in)
	if err != nil {
		t.Fatalf("post %q: %v", in.ClientMessageID, err)
	}
	return msg, queued
}

func (f *lcConsumeFixture) post(t *testing.T, in ProjectDialogMessageInput) ProjectDialogMessage {
	t.Helper()
	msg, _ := f.postInput(t, in)
	return msg
}

func (f *lcConsumeFixture) store(t *testing.T) *TaskStore {
	t.Helper()
	store, err := f.svc.taskStore(f.root)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	return store
}

func (f *lcConsumeFixture) getReceipt(t *testing.T, ctx context.Context, msgID string) ProjectInboxReceipt {
	t.Helper()
	receipt, err := f.store(t).ProjectInbox().GetReceipt(ctx, projectDialogInboxRequestID(msgID))
	if err != nil {
		t.Fatalf("GetReceipt(%s): %v", msgID, err)
	}
	return receipt
}

func lcConsumePending(t *testing.T, f *lcConsumeFixture, ctx context.Context) []RouterPendingUserInput {
	t.Helper()
	ledger := routerReplyLedgerForDB(f.store(t).db)
	scope := projectDialogScopeKey(f.ref.ProjectID, ProjectMainContextKey)
	pending, err := ledger.PendingUserInputs(ctx, f.root, scope)
	if err != nil {
		t.Fatalf("PendingUserInputs: %v", err)
	}
	return pending
}

// TestLCProjectDialogConsume covers single consumption of a saved project user
// message: the received receipt is marked consumed before the model call and the
// same message never reaches the model twice.
func TestLCProjectDialogConsume(t *testing.T) {
	t.Run("repeated_turn_calls_model_once_with_retransmit", func(t *testing.T) {
		ctx := context.Background()
		f := newLCConsumeFixture(t, "proj_consume_once", false)
		in := ProjectDialogMessageInput{
			Body: "只执行一次", Source: "desktop", Timeline: "main",
			ClientMessageID: "consume-1", ReplyID: "reply-1",
			Attachments: []ProjectDialogAttachment{{Kind: "file", Name: "a.txt", Ref: "att-1"}},
		}
		msg, queued := f.postInput(t, in)
		if !queued {
			t.Fatal("initial post did not create message")
		}
		store := f.store(t)
		requestID := projectDialogInboxRequestID(msg.ID)
		if requestID != "dialog:"+msg.ID {
			t.Fatalf("request id = %q, want dialog:%s", requestID, msg.ID)
		}
		wantSessionKey := RouterSessionKeyForProjectContext(f.ref.ProjectID, ProjectMainContextKey)
		var modelSawConsumed bool
		f.agent.inspect = func(c context.Context, _ RouterAgentRequest) {
			receipt, err := store.ProjectInbox().GetReceipt(c, requestID)
			if err != nil {
				t.Errorf("receipt inside model call: %v", err)
				return
			}
			modelSawConsumed = receipt.State == ProjectInboxConsumed && receipt.TurnID == requestID
		}
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
			t.Fatalf("first run: %v", err)
		}
		if !modelSawConsumed {
			t.Error("receipt was not consumed before model invocation")
		}
		receipt := f.getReceipt(t, ctx, msg.ID)
		if receipt.State != ProjectInboxConsumed || receipt.TurnID != requestID ||
			receipt.RootID != f.root || receipt.ProjectID != f.ref.ProjectID ||
			receipt.SessionKey != wantSessionKey || receipt.TaskID != "" ||
			receipt.BindingVersion != f.ref.Revision || receipt.ConsumedAt.IsZero() {
			t.Fatalf("receipt after run = %+v, want consumed with turn %s", receipt, requestID)
		}
		if pending := lcConsumePending(t, f, ctx); len(pending) != 1 ||
			pending[0].MessageID != msg.ID || pending[0].State != "pending" {
			t.Fatalf("pending inputs changed by consume: %+v", pending)
		}
		// Same-id retransmit keeps the original message and consumed receipt.
		replay, queued := f.postInput(t, in)
		if queued || replay.ID != msg.ID {
			t.Fatalf("replay = %+v queued=%v, want existing %s", replay, queued, msg.ID)
		}
		if _, err := f.svc.RunProjectDialogTurn(ctx, replay, 0); !errors.Is(err, ErrProjectDialogAlreadyConsumed) {
			t.Fatalf("repeated run err = %v, want ErrProjectDialogAlreadyConsumed", err)
		}
		if got := f.agent.calls.Load(); got != 1 {
			t.Fatalf("model calls after repeated run = %d, want 1", got)
		}
		if after := f.getReceipt(t, ctx, msg.ID); after.State != ProjectInboxConsumed ||
			after.TurnID != requestID {
			t.Fatalf("repeated run changed receipt = %+v", after)
		}
		// Processed receipts are also consumed results that must not re-call.
		if _, changed, err := store.ProjectInbox().ConfirmProcessed(ctx,
			ProjectInboxProcessRequest{RequestID: requestID, Evidence: "test-processed"}); err != nil || !changed {
			t.Fatalf("ConfirmProcessed changed=%v err=%v", changed, err)
		}
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); !errors.Is(err, ErrProjectDialogAlreadyConsumed) {
			t.Fatalf("processed repeat err = %v, want ErrProjectDialogAlreadyConsumed", err)
		}
		if got := f.agent.calls.Load(); got != 1 {
			t.Fatalf("model calls after processed repeat = %d, want 1", got)
		}
		if pending := lcConsumePending(t, f, ctx); len(pending) != 1 {
			t.Fatalf("pending inputs after repeats = %+v, want 1 pending", pending)
		}
	})

	t.Run("invalid_authorization_does_not_consume_and_retries", func(t *testing.T) {
		ctx := context.Background()
		f := newLCConsumeFixture(t, "proj_consume_auth", false)
		root, err := f.svc.Roots.GetRoot(f.root)
		if err != nil {
			t.Fatalf("GetRoot: %v", err)
		}
		msg := f.post(t, ProjectDialogMessageInput{
			Body: "请读取", Source: "desktop", ClientMessageID: "auth-1", ReplyID: "reply-auth",
		})
		defer f.svc.SetProjectDialogReadGrant(nil)
		f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{
			ActorID: "owner-1", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance,
			RootPath: root.RootPath, Capability: lcVerifiedReadCap(), ExpiresAt: time.Now().Add(-time.Minute),
		})
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); !errors.Is(err, ErrRouterReadUnauthorized) {
			t.Fatalf("expired grant err = %v, want ErrRouterReadUnauthorized", err)
		}
		f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{
			ActorID: "owner-1", ProjectID: "other-project", RootInstance: f.ref.RootInstance,
			RootPath: root.RootPath, Capability: lcVerifiedReadCap(),
		})
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); !errors.Is(err, ErrRouterReadUnauthorized) {
			t.Fatalf("wrong project grant err = %v, want ErrRouterReadUnauthorized", err)
		}
		if f.agent.calls.Load() != 0 {
			t.Fatalf("invalid authorization called model %d times, want 0", f.agent.calls.Load())
		}
		if receipt := f.getReceipt(t, ctx, msg.ID); receipt.State != ProjectInboxReceived ||
			!receipt.ConsumedAt.IsZero() {
			t.Fatalf("invalid authorization consumed receipt: %+v", receipt)
		}
		f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{
			ActorID: "owner-1", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance,
			RootPath: root.RootPath, Capability: lcVerifiedReadCap(),
		})
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
			t.Fatalf("retry with valid grant: %v", err)
		}
		if f.agent.calls.Load() != 1 {
			t.Fatalf("model calls after valid retry = %d, want 1", f.agent.calls.Load())
		}
		if receipt := f.getReceipt(t, ctx, msg.ID); receipt.State != ProjectInboxConsumed {
			t.Fatalf("receipt after valid retry = %+v, want consumed", receipt)
		}
	})

	t.Run("failure_before_consume_retries_after_consume_does_not", func(t *testing.T) {
		ctx := context.Background()
		f := newLCConsumeFixture(t, "proj_consume_failure", false)
		msg := f.post(t, ProjectDialogMessageInput{
			Body: "失败验证", Source: "desktop", ClientMessageID: "fail-1", ReplyID: "reply-fail",
		})
		requestID := projectDialogInboxRequestID(msg.ID)
		f.agent.setFail(errors.New("model failed after consume"))
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err == nil ||
			!strings.Contains(err.Error(), "model failed after consume") {
			t.Fatalf("first run err = %v, want agent failure", err)
		}
		if f.agent.calls.Load() != 1 {
			t.Fatalf("first failed run model calls = %d, want 1", f.agent.calls.Load())
		}
		receipt := f.getReceipt(t, ctx, msg.ID)
		if receipt.State != ProjectInboxConsumed || receipt.TurnID != requestID {
			t.Fatalf("receipt after agent failure = %+v, want consumed turn %s", receipt, requestID)
		}
		f.agent.setFail(nil)
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); !errors.Is(err, ErrProjectDialogAlreadyConsumed) {
			t.Fatalf("retry after consumed failure err = %v, want ErrProjectDialogAlreadyConsumed", err)
		}
		if f.agent.calls.Load() != 1 {
			t.Fatalf("retry after consumed failure called model %d times, want 1", f.agent.calls.Load())
		}
		if after := f.getReceipt(t, ctx, msg.ID); after.State != ProjectInboxConsumed ||
			after.TurnID != requestID {
			t.Fatalf("retry changed consumed receipt: %+v", after)
		}
		if pending := lcConsumePending(t, f, ctx); len(pending) != 1 || pending[0].State != "pending" {
			t.Fatalf("pending inputs changed by consumed failure: %+v", pending)
		}
	})

	t.Run("tampered_or_mismatched_input_not_trusted", func(t *testing.T) {
		ctx := context.Background()
		f := newLCConsumeFixture(t, "proj_consume_verify", false)
		msg := f.post(t, ProjectDialogMessageInput{
			Body: "  原文保留\n", Source: "desktop", Timeline: "main",
			ClientMessageID: "verify-1", ReplyID: "reply-verify",
			Attachments: []ProjectDialogAttachment{{Kind: "file", Name: "log.txt", Ref: "att-1"}},
		})
		if _, err := f.svc.EnsureProjectContext(ctx, EnsureProjectContextInput{
			RootID: f.root, Ref: f.ref, ContextKey: "task-other",
		}); err != nil {
			t.Fatalf("EnsureProjectContext(task-other): %v", err)
		}
		tampers := []struct {
			name   string
			mutate func(*ProjectDialogMessage)
		}{
			{"body", func(m *ProjectDialogMessage) { m.Body = "篡改后的正文" }},
			{"attachments", func(m *ProjectDialogMessage) {
				m.Attachments = []ProjectDialogAttachment{{Kind: "file", Ref: "forged"}}
			}},
			{"source", func(m *ProjectDialogMessage) { m.Source = "forged" }},
			{"origin", func(m *ProjectDialogMessage) { m.Origin = ProjectDialogOriginEvent }},
			{"context", func(m *ProjectDialogMessage) { m.ContextKey = "task-other" }},
		}
		for _, tc := range tampers {
			bad := msg
			tc.mutate(&bad)
			if _, err := f.svc.RunProjectDialogTurn(ctx, bad, 0); !errors.Is(err, ErrProjectDialogMessageMismatch) {
				t.Errorf("%s tamper err = %v, want ErrProjectDialogMessageMismatch", tc.name, err)
			}
			if receipt := f.getReceipt(t, ctx, msg.ID); receipt.State != ProjectInboxReceived {
				t.Errorf("%s tamper consumed receipt: %+v", tc.name, receipt)
			}
		}
		missing := msg
		missing.ID = "pmsg_missing"
		if _, err := f.svc.RunProjectDialogTurn(ctx, missing, 0); !errors.Is(err, ErrProjectDialogMessageNotFound) {
			t.Fatalf("missing stored message err = %v, want ErrProjectDialogMessageNotFound", err)
		}
		if f.agent.calls.Load() != 0 {
			t.Fatalf("tampered/missing inputs called model %d times, want 0", f.agent.calls.Load())
		}
		var prompt string
		f.agent.inspect = func(_ context.Context, req RouterAgentRequest) { prompt = req.Prompt }
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
			t.Fatalf("canonical retry: %v", err)
		}
		if !strings.Contains(prompt, msg.Body) {
			t.Fatalf("canonical body missing from prompt after rejected tampers")
		}
		if f.agent.calls.Load() != 1 {
			t.Fatalf("canonical retry model calls = %d, want 1", f.agent.calls.Load())
		}
		if receipt := f.getReceipt(t, ctx, msg.ID); receipt.State != ProjectInboxConsumed {
			t.Fatalf("canonical retry receipt = %+v, want consumed", receipt)
		}
	})
}
