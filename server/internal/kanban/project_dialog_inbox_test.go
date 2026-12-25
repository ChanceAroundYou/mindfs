package kanban

import (
	"strings"
	"testing"
)

// TestLCProjectDialogInbox 覆盖：新增用户原文、待答与 3a received 收据在同一
// 事务落库；收据请求号 dialog:<消息id> 关联来源，TaskID 恒空，附件不复制进
// 收据；同号重传不重置 consumed/processed/revoked，异号同文独立；事件、背景
// 与历史重传不建收据。
func TestLCProjectDialogInbox(t *testing.T) {
	ctx := t.Context()
	svc, _, rootID := newLCService(t, newLCContextAgent(false))
	store, err := svc.taskStore(rootID)
	if err != nil {
		t.Fatal(err)
	}
	ref := lcRef(rootID, "proj_dialog_inbox", "ri-inbox")
	inbox := store.ProjectInbox()
	in := ProjectDialogMessageInput{
		RootID: rootID, Ref: ref, ClientMessageID: "req-1",
		Body:        "  保留原文空格与换行.\n",
		Source:      "desktop",
		Attachments: []ProjectDialogAttachment{{Kind: "file", Name: "日志.txt", Ref: "att-1", Path: "/tmp/a.log"}},
	}
	wantSessionKey := RouterSessionKeyForProjectContext(ref.ProjectID, ProjectMainContextKey)

	// 触发器拒绝收据写入：原文、待答与收据必须同事务回滚，无半提交。
	if err := MigrateProjectMessagingSchema(store.db); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
CREATE TRIGGER fail_inbox BEFORE INSERT ON project_inbox_messages
BEGIN SELECT RAISE(ABORT, 'inbox storage failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, queued, err := svc.PostProjectDialogMessage(ctx, in); queued || err == nil || !strings.Contains(err.Error(), "inbox storage failure") {
		t.Fatalf("receipt failure did not roll acceptance back: queued=%v err=%v", queued, err)
	}
	messages, err := svc.ProjectDialogMessages(ctx, rootID, ref.ProjectID, ProjectMainContextKey)
	if err != nil || len(messages) != 0 {
		t.Fatalf("failed receipt left %d visible messages: %v", len(messages), err)
	}
	ledger := routerReplyLedgerForDB(store.db)
	scope := projectDialogScopeKey(ref.ProjectID, ProjectMainContextKey)
	if pending, err := ledger.PendingUserInputs(ctx, rootID, scope); err != nil || len(pending) != 0 {
		t.Fatalf("failed receipt left %d pending inputs: %+v err=%v", len(pending), pending, err)
	}
	if _, err := store.db.ExecContext(ctx, "DROP TRIGGER fail_inbox"); err != nil {
		t.Fatal(err)
	}

	// 新增用户消息：received 收据与原文、待答同事务落库。
	msg, queued, err := svc.PostProjectDialogMessage(ctx, in)
	if err != nil || !queued || msg.Sequence != 1 {
		t.Fatalf("post: %+v queued=%v err=%v", msg, queued, err)
	}
	requestID := "dialog:" + msg.ID
	receipt, err := inbox.GetReceipt(ctx, requestID)
	if err != nil {
		t.Fatalf("receipt after post: %v", err)
	}
	if receipt.RequestID != requestID || receipt.RootID != rootID || receipt.ProjectID != ref.ProjectID ||
		receipt.SessionKey != wantSessionKey || receipt.TaskID != "" ||
		receipt.State != ProjectInboxReceived || receipt.BindingVersion != ref.Revision {
		t.Fatalf("receipt identity = %+v", receipt)
	}
	// 正文保留原文；附件只留在 project_dialog_messages，不复制整段进收据。
	var body, payloadJSON string
	if err := store.db.QueryRowContext(ctx,
		`SELECT body, payload_json FROM project_inbox_messages WHERE request_id = ?`, requestID).Scan(&body, &payloadJSON); err != nil {
		t.Fatal(err)
	}
	if body != in.Body || payloadJSON != "" {
		t.Fatalf("receipt stored body=%q payload=%q, want raw body and no attachment copy", body, payloadJSON)
	}
	if pending, err := ledger.PendingUserInputs(ctx, rootID, scope); err != nil || len(pending) != 1 || pending[0].MessageID != msg.ID {
		t.Fatalf("pending after post: %+v err=%v", pending, err)
	}

	// 同号重传：返回原消息与原收据，收据状态不被重置。
	replay := func() ProjectDialogMessage {
		t.Helper()
		dupe, queued, err := svc.PostProjectDialogMessage(ctx, in)
		if err != nil || queued || dupe.ID != msg.ID {
			t.Fatalf("replay: %+v queued=%v err=%v", dupe, queued, err)
		}
		return dupe
	}
	replay()
	receipt, err = inbox.GetReceipt(ctx, requestID)
	if err != nil || receipt.State != ProjectInboxReceived || receipt.ReceivedAt.IsZero() {
		t.Fatalf("replay changed receipt: %+v err=%v", receipt, err)
	}
	if pending, err := ledger.PendingUserInputs(ctx, rootID, scope); err != nil || len(pending) != 1 {
		t.Fatalf("replay duplicated pending: %+v err=%v", pending, err)
	}

	// 消费与实际处理取证后，同号重传不重置 consumed/processed。
	target := ProjectInboxTarget{
		RootID: rootID, ProjectID: ref.ProjectID, SessionKey: wantSessionKey, BindingVersion: ref.Revision,
	}
	consumed, changed, err := inbox.Consume(ctx, ProjectInboxConsume{RequestID: requestID, TurnID: "turn-1", Target: target})
	if err != nil || !changed || consumed.State != ProjectInboxConsumed || consumed.TurnID != "turn-1" {
		t.Fatalf("consume: %+v changed=%v err=%v", consumed, changed, err)
	}
	replay()
	receipt, err = inbox.GetReceipt(ctx, requestID)
	if err != nil || receipt.State != ProjectInboxConsumed || receipt.TurnID != "turn-1" {
		t.Fatalf("replay reset consumed: %+v err=%v", receipt, err)
	}
	processed, changed, err := inbox.ConfirmProcessed(ctx, ProjectInboxProcessRequest{RequestID: requestID, Evidence: "turn-1 answered"})
	if err != nil || !changed || processed.State != ProjectInboxProcessed {
		t.Fatalf("process: %+v changed=%v err=%v", processed, changed, err)
	}
	replay()
	receipt, err = inbox.GetReceipt(ctx, requestID)
	if err != nil || receipt.State != ProjectInboxProcessed || receipt.ProcessEvidence != "turn-1 answered" {
		t.Fatalf("replay reset processed: %+v err=%v", receipt, err)
	}

	// 异号同文：新消息、新收据，状态独立。
	in2 := in
	in2.ClientMessageID = "req-2"
	msg2, queued, err := svc.PostProjectDialogMessage(ctx, in2)
	if err != nil || !queued || msg2.ID == msg.ID {
		t.Fatalf("same-text new message: %+v queued=%v err=%v", msg2, queued, err)
	}
	receipt2, err := inbox.GetReceipt(ctx, "dialog:"+msg2.ID)
	if err != nil || receipt2.State != ProjectInboxReceived || receipt2.RequestID != "dialog:"+msg2.ID {
		t.Fatalf("independent receipt: %+v err=%v", receipt2, err)
	}
	// revoked 终态：同号重传不重置。
	revokedCount, err := inbox.RevokeScope(ctx, ProjectInboxScope{
		RootID: rootID, ProjectID: ref.ProjectID, SessionKey: wantSessionKey,
	}, "terminal revoke")
	if err != nil || revokedCount != 1 {
		t.Fatalf("revoke scope: count=%d err=%v", revokedCount, err)
	}
	dupe2, queued, err := svc.PostProjectDialogMessage(ctx, in2)
	if err != nil || queued || dupe2.ID != msg2.ID {
		t.Fatalf("replay second: %+v queued=%v err=%v", dupe2, queued, err)
	}
	receipt2, err = inbox.GetReceipt(ctx, "dialog:"+msg2.ID)
	if err != nil || receipt2.State != ProjectInboxRevoked {
		t.Fatalf("replay reset revoked: %+v err=%v", receipt2, err)
	}

	// 事件与背景不建收据；历史重传不补派。
	for _, origin := range []string{ProjectDialogOriginEvent, ProjectDialogOriginSourceBackground} {
		evt, queued, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
			RootID: rootID, Ref: ref, ClientMessageID: "req-" + origin, Body: "背景或事件记录", Origin: origin,
		})
		if err != nil || !queued {
			t.Fatalf("post %s: queued=%v err=%v", origin, queued, err)
		}
		if _, err := inbox.GetReceipt(ctx, "dialog:"+evt.ID); err == nil {
			t.Fatalf("origin %s created receipt %s", origin, evt.ID)
		}
		dupe, queued, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
			RootID: rootID, Ref: ref, ClientMessageID: "req-" + origin, Body: "背景或事件记录", Origin: origin,
		})
		if err != nil || queued || dupe.ID != evt.ID {
			t.Fatalf("replay %s: %+v queued=%v err=%v", origin, dupe, queued, err)
		}
		if _, err := inbox.GetReceipt(ctx, "dialog:"+evt.ID); err == nil {
			t.Fatalf("replayed %s backfilled a receipt", origin)
		}
	}

	list, err := inbox.ListReceipts(ctx, ProjectInboxScope{RootID: rootID, ProjectID: ref.ProjectID}, "")
	if err != nil || len(list) != 2 {
		t.Fatalf("receipt list: count=%d err=%v, want only the two user messages", len(list), err)
	}
}
