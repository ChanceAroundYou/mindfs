package kanban

import (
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
