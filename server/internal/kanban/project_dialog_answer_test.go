package kanban

import (
	"errors"
	"strings"
	"testing"
)

func TestLCProjectDialogAnswer(t *testing.T) {
	ctx := t.Context()
	f := newLCDeltaFixture(t, "proj_answer")
	store, err := f.svc.taskStore(f.root)
	if err != nil {
		t.Fatal(err)
	}
	inbox := store.ProjectInbox()
	ledger := routerReplyLedgerForDB(store.db)
	post := func(id string) ProjectDialogMessage {
		return f.post(t, lcDeltaUser("原文", id, "user:"+id, "main"))
	}
	msg, other := post("a"), post("b")
	scope := projectDialogScopeKey(msg.ProjectID, msg.ContextKey)
	target := ProjectInboxTarget{RootID: f.root, ProjectID: f.ref.ProjectID,
		SessionKey: RouterSessionKeyForProjectContext(f.ref.ProjectID, msg.ContextKey), BindingVersion: f.ref.Revision}
	consume := func(m ProjectDialogMessage, turn string) {
		t.Helper()
		_, ok, err := inbox.Consume(ctx, ProjectInboxConsume{RequestID: "dialog:" + m.ID, TurnID: turn, Target: target})
		if err != nil || !ok {
			t.Fatalf("consume=%t err=%v", ok, err)
		}
	}
	const text = "  已核实。\n"
	reject := func(m ProjectDialogMessage, body string) {
		t.Helper()
		if err := commitProjectDialogAnswer(ctx, store, m, body); err == nil {
			t.Errorf("accepted invalid answer for %s: %q", m.ID, body)
		}
	}
	reject(msg, text)
	consume(msg, "dialog:"+msg.ID)
	reject(msg, " \n")
	wrong := msg
	wrong.ContextKey = "other"
	reject(wrong, text)
	wrong = msg
	wrong.ReplyID = "other"
	reject(wrong, text)
	wrong = msg
	wrong.Origin = ProjectDialogOriginEvent
	reject(wrong, text)
	if _, err := store.db.ExecContext(ctx, `
CREATE TRIGGER fail_processed BEFORE UPDATE OF state ON project_inbox_messages
WHEN NEW.state='processed' BEGIN SELECT RAISE(ABORT, 'reject evidence'); END`); err != nil {
		t.Fatal(err)
	}
	if err := commitProjectDialogAnswer(ctx, store, msg, text); err == nil || !strings.Contains(err.Error(), "reject evidence") {
		t.Errorf("missing final write failure: %v", err)
	}
	if rows, err := ledger.Replies(ctx, f.root, scope); err != nil || len(rows) != 0 {
		t.Fatalf("partial replies=%v err=%v", rows, err)
	}
	if rows, err := ledger.PendingUserInputs(ctx, f.root, scope); err != nil || len(rows) != 2 {
		t.Fatalf("partial pending=%v err=%v", rows, err)
	}
	if r, err := inbox.GetReceipt(ctx, "dialog:"+msg.ID); err != nil || r.State != ProjectInboxConsumed || r.ProcessEvidence != "" {
		t.Fatalf("partial receipt=%+v err=%v", r, err)
	}
	if _, err := store.db.ExecContext(ctx, "DROP TRIGGER fail_processed"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := commitProjectDialogAnswer(ctx, store, msg, text); err != nil {
			t.Fatal(err)
		}
	}
	reject(msg, strings.TrimSpace(text))
	wantID := "answer:" + msg.ID
	r, err := inbox.GetReceipt(ctx, "dialog:"+msg.ID)
	if err != nil || r.State != ProjectInboxProcessed || r.ProcessEvidence != wantID {
		t.Errorf("receipt=%+v err=%v", r, err)
	}
	rows, err := ledger.Replies(ctx, f.root, scope)
	if err != nil || len(rows) != 1 {
		t.Fatalf("replies=%v err=%v", rows, err)
	}
	got := rows[0]
	if got.ReplyID != wantID || got.MessageID != msg.ID || got.ReplyToID != msg.ReplyID || got.TurnKind != RouterReplyTurnUser || got.TurnID != r.TurnID || got.State != RouterReplyStateRecorded || got.Body != text {
		t.Fatalf("reply=%+v", got)
	}
	if pending, err := ledger.PendingUserInputs(ctx, f.root, scope); err != nil || len(pending) != 1 || pending[0].MessageID != other.ID {
		t.Fatalf("pending=%v err=%v", pending, err)
	}
	var linked string
	err = store.db.QueryRowContext(ctx, `SELECT answered_reply_id FROM router_pending_user_inputs
WHERE root_id=? AND scope_key=? AND message_id=? AND state='answered'`, f.root, scope, msg.ID).Scan(&linked)
	if err != nil || linked != wantID {
		t.Fatalf("answered reply=%q err=%v", linked, err)
	}
	consume(other, "wrong-turn")
	reject(other, text)
	late := post("late")
	consume(late, "dialog:"+late.ID)
	if _, err := inbox.RevokeScope(ctx, ProjectInboxScope{RootID: f.root, ProjectID: msg.ProjectID, SessionKey: target.SessionKey}, "stop"); err != nil {
		t.Fatal(err)
	}
	reject(late, text)
	stale := post("stale")
	consume(stale, "dialog:"+stale.ID)
	if _, err := store.db.ExecContext(ctx, "UPDATE project_contexts SET revision=revision+1 WHERE project_id=?", msg.ProjectID); err != nil {
		t.Fatal(err)
	}
	reject(stale, text)
	if rows, err := ledger.Replies(ctx, f.root, scope); err != nil || len(rows) != 1 {
		t.Fatalf("late replies=%v err=%v", rows, err)
	}
}

// TestLCProjectDialogAnswerReplay 覆盖重传证据链（G-WTQ p3）：
// ① 已投影的同文答复重传仍成功，回复状态保持 projected 不回退，收据证据不重写；
// ② 两条不同用户消息收到同文答复时，各自拿到独立处理证据（收据证据、已答待答行、
// 回复行全部按消息分开）；③ processed 证据与重传答复不符、或缺少对应待答行时，
// 拒绝并回滚：不补造回复，收据与其余待答行、账本记录一律不动。
func TestLCProjectDialogAnswerReplay(t *testing.T) {
	ctx := t.Context()
	f := newLCDeltaFixture(t, "proj_answer_replay")
	store, err := f.svc.taskStore(f.root)
	if err != nil {
		t.Fatal(err)
	}
	inbox := store.ProjectInbox()
	ledger := routerReplyLedgerForDB(store.db)
	post := func(body, id string) ProjectDialogMessage {
		return f.post(t, lcDeltaUser(body, id, "user:"+id, "main"))
	}
	msg := post("原文", "replay-a")
	scope := projectDialogScopeKey(msg.ProjectID, msg.ContextKey)
	target := ProjectInboxTarget{RootID: f.root, ProjectID: f.ref.ProjectID,
		SessionKey: RouterSessionKeyForProjectContext(f.ref.ProjectID, msg.ContextKey), BindingVersion: f.ref.Revision}
	consume := func(m ProjectDialogMessage, turn string) {
		t.Helper()
		_, ok, err := inbox.Consume(ctx, ProjectInboxConsume{RequestID: "dialog:" + m.ID, TurnID: turn, Target: target})
		if err != nil || !ok {
			t.Fatalf("consume=%t err=%v", ok, err)
		}
	}
	const text = "  已核实。\n"

	// ① 投影之后的同文重传：状态保持 projected，收据证据不重写。
	consume(msg, "dialog:"+msg.ID)
	if err := commitProjectDialogAnswer(ctx, store, msg, text); err != nil {
		t.Fatal(err)
	}
	if ok, err := ledger.ProjectReply(ctx, f.root, scope, "answer:"+msg.ID); err != nil || !ok {
		t.Fatalf("project reply: ok=%t err=%v", ok, err)
	}
	if err := commitProjectDialogAnswer(ctx, store, msg, text); err != nil {
		t.Fatalf("replay after projection: %v", err)
	}
	got, found, err := ledger.FindReply(ctx, f.root, scope, "answer:"+msg.ID)
	if err != nil || !found || got.State != RouterReplyStateProjected || got.Body != text {
		t.Fatalf("reply after replay=%+v found=%t err=%v", got, found, err)
	}
	r, err := inbox.GetReceipt(ctx, "dialog:"+msg.ID)
	if err != nil || r.State != ProjectInboxProcessed || r.ProcessEvidence != "answer:"+msg.ID || r.TurnID != "dialog:"+msg.ID {
		t.Fatalf("receipt after replay=%+v err=%v", r, err)
	}
	// 被拒的重传同样不得动状态：换文重传被拒后回复仍是 projected。
	if err := commitProjectDialogAnswer(ctx, store, msg, strings.TrimSpace(text)); err == nil {
		t.Error("replay with different text was accepted")
	}
	if got, found, err := ledger.FindReply(ctx, f.root, scope, "answer:"+msg.ID); err != nil || !found || got.State != RouterReplyStateProjected {
		t.Fatalf("rejected replay mutated reply=%+v found=%t err=%v", got, found, err)
	}

	// ② 两条不同用户消息同文答复：处理证据逐条独立。
	first, second := post("同文", "replay-b"), post("同文", "replay-c")
	consume(first, "dialog:"+first.ID)
	consume(second, "dialog:"+second.ID)
	if err := commitProjectDialogAnswer(ctx, store, first, text); err != nil {
		t.Fatal(err)
	}
	if err := commitProjectDialogAnswer(ctx, store, second, text); err != nil {
		t.Fatal(err)
	}
	for _, m := range []ProjectDialogMessage{first, second} {
		want := "answer:" + m.ID
		r, err := inbox.GetReceipt(ctx, "dialog:"+m.ID)
		if err != nil || r.State != ProjectInboxProcessed || r.ProcessEvidence != want {
			t.Fatalf("receipt %s=%+v err=%v", m.ID, r, err)
		}
		row, found, err := ledger.FindReply(ctx, f.root, scope, want)
		if err != nil || !found || row.MessageID != m.ID || row.TurnKind != RouterReplyTurnUser || row.Body != text {
			t.Fatalf("reply %s=%+v found=%t err=%v", want, row, found, err)
		}
		var linked string
		err = store.db.QueryRowContext(ctx, `SELECT answered_reply_id FROM router_pending_user_inputs
WHERE root_id=? AND scope_key=? AND message_id=? AND state='answered'`, f.root, scope, m.ID).Scan(&linked)
		if err != nil || linked != want {
			t.Fatalf("answered %s=%q err=%v", m.ID, linked, err)
		}
	}
	if rows, err := ledger.PendingUserInputs(ctx, f.root, scope); err != nil || len(rows) != 0 {
		t.Fatalf("pending after same-text pair=%v err=%v", rows, err)
	}

	// ③a processed 证据与重传答复不符：拒绝，不补造回复，其余记录不动。
	bad := post("证据错位", "replay-d")
	consume(bad, "dialog:"+bad.ID)
	if _, changed, err := inbox.ConfirmProcessed(ctx, ProjectInboxProcessRequest{
		RequestID: "dialog:" + bad.ID, Evidence: "bogus-evidence",
	}); err != nil || !changed {
		t.Fatalf("corrupt evidence: changed=%t err=%v", changed, err)
	}
	if err := commitProjectDialogAnswer(ctx, store, bad, text); !errors.Is(err, ErrProjectInboxConflict) {
		t.Errorf("bad evidence replay err=%v, want conflict", err)
	}
	if _, found, err := ledger.FindReply(ctx, f.root, scope, "answer:"+bad.ID); err != nil || found {
		t.Fatalf("bad evidence fabricated reply found=%t err=%v", found, err)
	}
	r, err = inbox.GetReceipt(ctx, "dialog:"+bad.ID)
	if err != nil || r.State != ProjectInboxProcessed || r.ProcessEvidence != "bogus-evidence" {
		t.Fatalf("receipt mutated by bad replay=%+v err=%v", r, err)
	}

	// ③b 缺对应待答行：拒绝补造回复，事务整体回滚，其余记录不动。
	missing := post("缺待答行", "replay-e")
	consume(missing, "dialog:"+missing.ID)
	if _, err := store.db.ExecContext(ctx,
		`DELETE FROM router_pending_user_inputs WHERE root_id=? AND scope_key=? AND message_id=?`,
		f.root, scope, missing.ID); err != nil {
		t.Fatal(err)
	}
	err = commitProjectDialogAnswer(ctx, store, missing, text)
	if err == nil || !strings.Contains(err.Error(), "no matching pending input") {
		t.Errorf("missing pending row err=%v", err)
	}
	if _, found, err := ledger.FindReply(ctx, f.root, scope, "answer:"+missing.ID); err != nil || found {
		t.Fatalf("rolled-back attempt left reply found=%t err=%v", found, err)
	}
	r, err = inbox.GetReceipt(ctx, "dialog:"+missing.ID)
	if err != nil || r.State != ProjectInboxConsumed || r.ProcessEvidence != "" {
		t.Fatalf("receipt mutated by rolled-back attempt=%+v err=%v", r, err)
	}
	rows, err := ledger.Replies(ctx, f.root, scope)
	if err != nil || len(rows) != 3 {
		t.Fatalf("reply ledger mutated: count=%d err=%v, want only the three earlier replies", len(rows), err)
	}
	pending, err := ledger.PendingUserInputs(ctx, f.root, scope)
	if err != nil || len(pending) != 1 || pending[0].MessageID != bad.ID {
		t.Fatalf("pending mutated=%v err=%v", pending, err)
	}
}
