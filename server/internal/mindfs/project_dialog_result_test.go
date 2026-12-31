package mindfs

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
)

// TestLCProjectDialogResult 只读回某条项目对话消息的答复结果。阶段来自 3a 收据；
// 正文只在 processed 且原回合、原消息、reply_to、answer:消息号与处理证据全部
// 对上时给出。撤权、跨项目、旧绑定、伪证据或缺失一律不出正文并明确报错。
func TestLCProjectDialogResult(t *testing.T) {
	t.Run("processed_returns_only_the_exact_messages_answer", func(t *testing.T) {
		ctx := t.Context()
		f := newLCConsumeFixture(t, "proj_result_exact", false)
		first := f.post(t, lcDeltaUser("核实一下", "a", "ra", "main"))
		// 同文不同 ID：第二条消息有自己的请求号、回合和答复。
		same := lcDeltaUser("核实一下", "b", "rb", "main")
		same.RootID, same.Ref = f.root, f.ref
		second, queued, err := f.svc.PostProjectDialogMessage(ctx, same)
		if err != nil || !queued {
			t.Fatalf("post second=%v err=%v", queued, err)
		}
		for _, msg := range []ProjectDialogMessage{first, second} {
			if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
				t.Fatalf("turn %s: %v", msg.ID, err)
			}
		}
		binding := lcResolveBinding(t, f, ctx, f.ref.ProjectID, ProjectMainContextKey)
		for _, msg := range []ProjectDialogMessage{first, second} {
			before := newLCResultLedgerState(t, f, ctx, msg)
			got, err := f.svc.ProjectDialogResult(ctx, binding, msg.ID)
			if err != nil {
				t.Fatalf("result %s: %v", msg.ID, err)
			}
			if got.MessageID != msg.ID || got.State != ProjectInboxProcessed ||
				got.ReplyID != "answer:"+msg.ID || got.Body == "" || got.Body != "reply:"+msg.ContextKey {
				t.Fatalf("result %s = %+v", msg.ID, got)
			}
			before.assertUnchanged(t, f, ctx, msg)
		}
	})

	t.Run("received_and_unanswered_turn_expose_phase_without_body", func(t *testing.T) {
		ctx := t.Context()
		f := newLCConsumeFixture(t, "proj_result_phase", false)
		msg := f.post(t, lcDeltaUser("还没消费", "a", "ra", "main"))
		before := newLCResultLedgerState(t, f, ctx, msg)
		got, err := f.svc.ProjectDialogResult(ctx, lcResolveBinding(t, f, ctx, f.ref.ProjectID, msg.ContextKey), msg.ID)
		if err != nil || got.State != ProjectInboxReceived || got.ReplyID != "" || got.Body != "" || got.MessageID != msg.ID {
			t.Fatalf("received result = %+v err=%v", got, err)
		}
		before.assertUnchanged(t, f, ctx, msg)
		// 消费后模型失败：只有 consumed 阶段和一条待答，没有正文。
		f.agent.setFail(errors.New("turn failed before answer"))
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err == nil {
			t.Fatal("expected failed turn")
		}
		f.agent.setFail(nil)
		after := newLCResultLedgerState(t, f, ctx, msg)
		got, err = f.svc.ProjectDialogResult(ctx, lcResolveBinding(t, f, ctx, f.ref.ProjectID, msg.ContextKey), msg.ID)
		if err != nil || got.State != ProjectInboxConsumed || got.ReplyID != "" || got.Body != "" {
			t.Fatalf("consumed result = %+v err=%v", got, err)
		}
		if r := f.getReceipt(t, ctx, msg.ID); r.State != ProjectInboxConsumed {
			t.Fatalf("receipt changed by read: %+v", r)
		}
		after.assertUnchanged(t, f, ctx, msg)
	})

	t.Run("retransmitted_message_reads_the_original_evidence", func(t *testing.T) {
		ctx := t.Context()
		f := newLCConsumeFixture(t, "proj_result_retransmit", false)
		in := lcDeltaUser("断线重传", "a", "ra", "main")
		msg := f.post(t, in)
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
			t.Fatalf("turn: %v", err)
		}
		want, err := f.svc.ProjectDialogResult(ctx, lcResolveBinding(t, f, ctx, f.ref.ProjectID, msg.ContextKey), msg.ID)
		if err != nil || want.Body == "" {
			t.Fatalf("first read = %+v err=%v", want, err)
		}
		// 关闭原 Router 与库连接，新服务只拿到同一根目录与项目身份。
		f.rs.Close()
		if err := f.store(t).Close(); err != nil {
			t.Fatal(err)
		}
		svc := NewService(f.svc.Roots)
		svc.SetRouterConfig(f.svc.RouterConfig())
		svc.SetRouterAgent(f.agent)
		f.svc = svc
		rs := svc.RouterServiceForRoot(f.root)
		t.Cleanup(rs.Close)
		store := f.store(t)
		t.Cleanup(func() { store.Close() })

		// 重传同一条原文：返回原消息，不新建、不重开回合。
		replay, queued := f.postInput(t, in)
		if queued || replay.ID != msg.ID {
			t.Fatalf("replay = %+v queued=%v, want %s", replay, queued, msg.ID)
		}
		got, err := f.svc.ProjectDialogResult(ctx, lcResolveBinding(t, f, ctx, f.ref.ProjectID, msg.ContextKey), msg.ID)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("replay read = %+v err=%v, want %+v", got, err, want)
		}
		if f.agent.calls.Load() != 1 {
			t.Fatalf("model calls = %d, want 1", f.agent.calls.Load())
		}
	})

	t.Run("revoked_message_withholds_the_body", func(t *testing.T) {
		ctx := t.Context()
		f := newLCConsumeFixture(t, "proj_result_revoked", false)
		msg := f.post(t, lcDeltaUser("撤权后不回正文", "a", "ra", "main"))
		store := f.store(t)
		n, err := store.ProjectInbox().RevokeScope(ctx, ProjectInboxScope{
			RootID: f.root, ProjectID: msg.ProjectID,
			SessionKey: RouterSessionKeyForProjectContext(msg.ProjectID, msg.ContextKey),
		}, "withdraw")
		if err != nil || n != 1 {
			t.Fatalf("revoke n=%d err=%v", n, err)
		}
		got, err := f.svc.ProjectDialogResult(ctx, lcResolveBinding(t, f, ctx, f.ref.ProjectID, msg.ContextKey), msg.ID)
		if !errors.Is(err, ErrProjectInboxRevoked) || got.Body != "" || got.ReplyID != "" || got.State != ProjectInboxRevoked {
			t.Fatalf("revoked read = %+v err=%v", got, err)
		}
	})

	t.Run("other_project_message_is_not_readable_from_this_binding", func(t *testing.T) {
		ctx := t.Context()
		f := newLCConsumeFixture(t, "proj_result_project", false)
		other := lcDeltaUser("另一个项目的同文", "a", "ra", "main")
		other.RootID = f.root
		other.Ref = f.ref
		other.Ref.ProjectID = "other-project"
		msg, _, err := f.svc.PostProjectDialogMessage(ctx, other)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
			t.Fatalf("turn: %v", err)
		}
		if _, err := f.svc.EnsureProjectContext(ctx, EnsureProjectContextInput{
			RootID: f.root, Ref: f.ref, ContextKey: ProjectMainContextKey,
		}); err != nil {
			t.Fatal(err)
		}
		binding := lcResolveBinding(t, f, ctx, f.ref.ProjectID, ProjectMainContextKey)
		got, err := f.svc.ProjectDialogResult(ctx, binding, msg.ID)
		if !errors.Is(err, ErrProjectDialogResultTargetMismatch) || got.Body != "" {
			t.Fatalf("cross project read = %+v err=%v", got, err)
		}
		// 本项目消息在自己的绑定下仍可读。
		own := f.post(t, lcDeltaUser("本项目消息", "b", "rb", "main"))
		if _, err := f.svc.RunProjectDialogTurn(ctx, own, 0); err != nil {
			t.Fatalf("own turn: %v", err)
		}
		got, err = f.svc.ProjectDialogResult(ctx, lcResolveBinding(t, f, ctx, f.ref.ProjectID, own.ContextKey), own.ID)
		if err != nil || got.State != ProjectInboxProcessed || got.Body == "" {
			t.Fatalf("own read = %+v err=%v", got, err)
		}
	})

	t.Run("stale_binding_withholds_the_body", func(t *testing.T) {
		ctx := t.Context()
		f := newLCConsumeFixture(t, "proj_result_stale", false)
		msg := f.post(t, lcDeltaUser("换绑前的结果", "a", "ra", "main"))
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
			t.Fatalf("turn: %v", err)
		}
		stale := lcResolveBinding(t, f, ctx, f.ref.ProjectID, msg.ContextKey)
		newer := f.ref
		newer.Revision++
		if _, err := f.svc.EnsureProjectContext(ctx, EnsureProjectContextInput{
			RootID: f.root, Ref: newer, ContextKey: msg.ContextKey,
		}); err != nil {
			t.Fatal(err)
		}
		for name, binding := range map[string]ProjectContext{"stale": stale, "rebound": lcResolveBinding(t, f, ctx, f.ref.ProjectID, msg.ContextKey)} {
			got, err := f.svc.ProjectDialogResult(ctx, binding, msg.ID)
			if !errors.Is(err, ErrProjectDialogResultTargetMismatch) || got.Body != "" {
				t.Errorf("%s binding read = %+v err=%v", name, got, err)
			}
		}
	})

	t.Run("missing_message_has_no_result", func(t *testing.T) {
		ctx := t.Context()
		f := newLCConsumeFixture(t, "proj_result_missing", false)
		if _, err := f.svc.EnsureProjectContext(ctx, EnsureProjectContextInput{
			RootID: f.root, Ref: f.ref, ContextKey: ProjectMainContextKey,
		}); err != nil {
			t.Fatal(err)
		}
		binding := lcResolveBinding(t, f, ctx, f.ref.ProjectID, ProjectMainContextKey)
		got, err := f.svc.ProjectDialogResult(ctx, binding, "pmsg_missing")
		if !errors.Is(err, ErrProjectDialogResultNotFound) || got.Body != "" || got.State != "" {
			t.Fatalf("missing read = %+v err=%v", got, err)
		}
		// 非用户来源没有用户收件收据，不能凭正文猜成一条待答消息。
		event := f.post(t, lcDeltaEvent("事件不是用户消息", "e", "re", "worker", "main"))
		got, err = f.svc.ProjectDialogResult(ctx, binding, event.ID)
		if !errors.Is(err, ErrProjectDialogResultNotFound) || got.Body != "" {
			t.Fatalf("event read = %+v err=%v", got, err)
		}
		if _, err := f.svc.ProjectDialogResult(ctx, binding, "  "); !errors.Is(err, ErrProjectDialogResultInvalid) {
			t.Fatalf("blank id err = %v", err)
		}
		if f.agent.calls.Load() != 0 {
			t.Fatalf("model calls = %d, want 0", f.agent.calls.Load())
		}
	})

	t.Run("damaged_evidence_never_yields_a_body", func(t *testing.T) {
		tamper := []struct {
			name string
			stmt string
			arg  func(ProjectDialogMessage) string
		}{
			{"forged_evidence", `UPDATE project_inbox_messages SET process_evidence='answer:pmsg_forged' WHERE request_id=?`,
				func(m ProjectDialogMessage) string { return projectDialogInboxRequestID(m.ID) }},
			{"forged_message", `UPDATE router_reply_ledger SET message_id='pmsg_forged' WHERE reply_id=?`,
				func(m ProjectDialogMessage) string { return "answer:" + m.ID }},
			{"forged_kind", `UPDATE router_reply_ledger SET kind='start_runflow' WHERE reply_id=?`,
				func(m ProjectDialogMessage) string { return "answer:" + m.ID }},
			{"forged_turn", `UPDATE router_reply_ledger SET turn_id='turn-foreign' WHERE reply_id=?`,
				func(m ProjectDialogMessage) string { return "answer:" + m.ID }},
			{"forged_receipt_turn", `UPDATE project_inbox_messages SET turn_id='turn-foreign' WHERE request_id=?`,
				func(m ProjectDialogMessage) string { return projectDialogInboxRequestID(m.ID) }},
			{"blank_evidence", `UPDATE project_inbox_messages SET process_evidence='' WHERE request_id=?`,
				func(m ProjectDialogMessage) string { return projectDialogInboxRequestID(m.ID) }},
			{"forged_reply_to", `UPDATE router_reply_ledger SET reply_to_id='dialog:other' WHERE reply_id=?`,
				func(m ProjectDialogMessage) string { return "answer:" + m.ID }},
			{"missing_reply", `DELETE FROM router_reply_ledger WHERE reply_id=?`,
				func(m ProjectDialogMessage) string { return "answer:" + m.ID }},
			{"altered_message", `UPDATE project_dialog_messages SET body='被改写的正文' WHERE id=?`,
				func(m ProjectDialogMessage) string { return m.ID }},
			{"blank_answer", `UPDATE router_reply_ledger SET body='' WHERE reply_id=?`,
				func(m ProjectDialogMessage) string { return "answer:" + m.ID }},
		}
		for _, tc := range tamper {
			t.Run(tc.name, func(t *testing.T) {
				ctx := t.Context()
				f := newLCConsumeFixture(t, "proj_result_damaged", false)
				msg := f.post(t, lcDeltaUser("证据损坏", "a", "ra", "main"))
				if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
					t.Fatalf("turn: %v", err)
				}
				store := f.store(t)
				if _, err := store.db.ExecContext(ctx, tc.stmt, tc.arg(msg)); err != nil {
					t.Fatal(err)
				}
				got, err := f.svc.ProjectDialogResult(ctx, lcResolveBinding(t, f, ctx, f.ref.ProjectID, msg.ContextKey), msg.ID)
				if err == nil || got.Body != "" || got.ReplyID != "" {
					t.Fatalf("damaged read = %+v err=%v", got, err)
				}
				if r := f.getReceipt(t, ctx, msg.ID); r.State != ProjectInboxProcessed {
					t.Fatalf("read changed receipt: %+v", r)
				}
				if f.agent.calls.Load() != 1 {
					t.Fatalf("model calls = %d, want 1", f.agent.calls.Load())
				}
			})
		}
	})
}

func lcResolveBinding(t *testing.T, f *lcConsumeFixture, ctx context.Context, projectID, contextKey string) ProjectContext {
	t.Helper()
	binding, ok, err := f.svc.ResolveProjectContext(ctx, f.root, projectID, contextKey)
	if err != nil || !ok {
		t.Fatalf("resolve %s/%s: ok=%t err=%v", projectID, contextKey, ok, err)
	}
	return binding
}

// lcResultLedgerState 快照待答与答复投影状态，用于断言只读不回写。
type lcResultLedgerState struct {
	calls   int64
	pending []RouterPendingUserInput
	found   bool
	applied bool
	state   string
	body    string
}

func newLCResultLedgerState(t *testing.T, f *lcConsumeFixture, ctx context.Context, msg ProjectDialogMessage) lcResultLedgerState {
	t.Helper()
	ledger := routerReplyLedgerForDB(f.store(t).db)
	scope := projectDialogScopeKey(msg.ProjectID, msg.ContextKey)
	replyID := "answer:" + msg.ID
	rec, found, err := ledger.FindReply(ctx, f.root, scope, replyID)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := ledger.ReplyApplied(ctx, f.root, scope, replyID)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := ledger.PendingUserInputs(ctx, f.root, scope)
	if err != nil {
		t.Fatal(err)
	}
	return lcResultLedgerState{
		calls: f.agent.calls.Load(), pending: pending, found: found, applied: applied,
		state: rec.State, body: rec.Body,
	}
}

func (s lcResultLedgerState) assertUnchanged(t *testing.T, f *lcConsumeFixture, ctx context.Context, msg ProjectDialogMessage) {
	t.Helper()
	got := newLCResultLedgerState(t, f, ctx, msg)
	if got.calls != s.calls || got.found != s.found || got.applied != s.applied ||
		got.state != s.state || got.body != s.body || !slices.Equal(got.pending, s.pending) {
		t.Fatalf("read changed ledger state: before=%+v after=%+v", s, got)
	}
}
