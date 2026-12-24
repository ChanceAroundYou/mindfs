package kanban

import (
	"context"
	"errors"
	"testing"
)

func lcMessageReplayTerminalRevocation(t *testing.T) {
	ctx := context.Background()
	sender, receiver := lcOpenMessagePair(t)
	inbox := receiver.ProjectInbox()
	q := receiver.MessageQueue()
	link := &lcMessageLink{online: true, target: receiver}
	delivery := sender.ProjectDelivery(link)
	target := ProjectInboxTarget{
		RootID: "root-a", ProjectID: "proj-a", TaskID: "task-term", BindingVersion: 0,
	}

	// A：先经发送端首投，接收端已落库并带队列行，但回执丢失；发送端仍 pending。
	reqA := ProjectInboxRequest{
		RequestID: "req-term-a",
		Scope:     ProjectInboxScope{RootID: "root-a", ProjectID: "proj-a", TaskID: "task-term"},
		Body:      "cancel me", Queue: &QueuedMessage{TargetKind: MessageTargetRouter},
	}
	if _, _, err := delivery.Submit(ctx, reqA); err != nil {
		t.Fatalf("Submit A: %v", err)
	}
	link.dropNextReceipt()
	if _, err := delivery.Deliver(ctx, reqA.RequestID); !errors.Is(err, errLCMessageReceiptLost) {
		t.Fatalf("Deliver A lost receipt err = %v", err)
	}
	// B：已送入 turn 但尚未处理。
	reqB := ProjectInboxRequest{
		RequestID: "req-term-b",
		Scope:     ProjectInboxScope{RootID: "root-a", ProjectID: "proj-a", TaskID: "task-term"},
		Body:      "already in turn",
	}
	if _, _, err := inbox.Receive(ctx, reqB); err != nil {
		t.Fatalf("Receive B: %v", err)
	}
	if _, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: reqB.RequestID, TurnID: "turn-b", Target: target,
	}); err != nil || !transitioned {
		t.Fatalf("Consume B transitioned=%v err=%v", transitioned, err)
	}
	// C：已完成处理，终态撤权保留其既有完成证据。
	reqC := ProjectInboxRequest{
		RequestID: "req-term-c",
		Scope:     ProjectInboxScope{RootID: "root-a", ProjectID: "proj-a", TaskID: "task-term"},
		Body:      "already processed",
	}
	if _, _, err := inbox.Receive(ctx, reqC); err != nil {
		t.Fatalf("Receive C: %v", err)
	}
	if _, _, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: reqC.RequestID, TurnID: "turn-c", Target: target,
	}); err != nil {
		t.Fatalf("Consume C: %v", err)
	}
	if _, _, err := inbox.ConfirmProcessed(ctx, ProjectInboxProcessRequest{
		RequestID: reqC.RequestID, Evidence: "reply:done-before-terminal",
	}); err != nil {
		t.Fatalf("ConfirmProcessed C: %v", err)
	}
	receiptABefore, err := inbox.GetReceipt(ctx, reqA.RequestID)
	if err != nil || receiptABefore.QueueMessageID == "" {
		t.Fatalf("A receipt before revoke = %+v err=%v", receiptABefore, err)
	}
	if pending, err := q.ListPending(ctx, "task-term"); err != nil || len(pending) != 1 {
		t.Fatalf("queue pending before revoke = %+v err=%v", pending, err)
	}

	affected, err := inbox.RevokeTask(ctx, "root-a", "task-term", "task terminal: cancelled")
	if err != nil || affected != 2 {
		t.Fatalf("RevokeTask affected=%d err=%v, want 2 (A received, B consumed)", affected, err)
	}
	revokedA, err := inbox.GetReceipt(ctx, reqA.RequestID)
	if err != nil || revokedA.State != ProjectInboxRevoked || revokedA.RevokedAt.IsZero() ||
		revokedA.RevokeReason != "task terminal: cancelled" || revokedA.TurnID != "" {
		t.Fatalf("revoked A receipt = %+v err=%v", revokedA, err)
	}
	revokedB, err := inbox.GetReceipt(ctx, reqB.RequestID)
	if err != nil || revokedB.State != ProjectInboxRevoked || revokedB.TurnID != "turn-b" ||
		revokedB.ConsumedAt.IsZero() || !revokedB.ProcessedAt.IsZero() {
		t.Fatalf("revoked B receipt = %+v err=%v", revokedB, err)
	}
	processedC, err := inbox.GetReceipt(ctx, reqC.RequestID)
	if err != nil || processedC.State != ProjectInboxProcessed ||
		processedC.ProcessEvidence != "reply:done-before-terminal" {
		t.Fatalf("processed C receipt after revoke = %+v err=%v", processedC, err)
	}
	if _, err := q.GetMessage(ctx, revokedA.QueueMessageID); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("revoked queue message err = %v, want discarded", err)
	}
	if pending, err := q.ListPending(ctx, "task-term"); err != nil || len(pending) != 0 {
		t.Fatalf("queue pending after revoke = %+v err=%v", pending, err)
	}
	if _, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: reqA.RequestID, TurnID: "turn-late", Target: target,
	}); !errors.Is(err, ErrProjectInboxRevoked) || transitioned {
		t.Fatalf("late Consume revoked A transitioned=%v err=%v", transitioned, err)
	}
	if _, transitioned, err := inbox.ConfirmProcessed(ctx, ProjectInboxProcessRequest{
		RequestID: reqB.RequestID, Evidence: "late-process",
	}); !errors.Is(err, ErrProjectInboxRevoked) || transitioned {
		t.Fatalf("late Process revoked B transitioned=%v err=%v", transitioned, err)
	}
	replay, created, err := inbox.Receive(ctx, reqA)
	if err != nil || created || replay.State != ProjectInboxRevoked ||
		replay.RevokeReason != "task terminal: cancelled" {
		t.Fatalf("revoked retransmit = %+v created=%v err=%v", replay, created, err)
	}
	if got := lcInboxRowCount(t, receiver); got != 3 {
		t.Fatalf("inbox rows after revoked replays = %d, want 3", got)
	}

	// 发送端丢回执后重试：接收端只返回原 revoked 收据，不入队、不消费、不重开工。
	calls := link.deliverCount()
	sent, err := delivery.Deliver(ctx, reqA.RequestID)
	if err != nil || sent.State != ProjectInboxRevoked {
		t.Fatalf("Deliver after revoke = %+v err=%v", sent, err)
	}
	if link.deliverCount() != calls+1 {
		t.Fatalf("sender retry calls=%d, want %d", link.deliverCount(), calls+1)
	}
	record, err := delivery.GetRecord(ctx, reqA.RequestID)
	if err != nil || record.State != ProjectDeliveryDelivered || record.Receipt.State != ProjectInboxRevoked {
		t.Fatalf("sender record after revoked retry = %+v err=%v", record, err)
	}
	if pending, err := q.ListPending(ctx, "task-term"); err != nil || len(pending) != 0 {
		t.Fatalf("revoked retransmit re-queued work: %+v err=%v", pending, err)
	}
	if _, transitioned, err := inbox.Consume(ctx, ProjectInboxConsume{
		RequestID: reqA.RequestID, TurnID: "turn-late-2", Target: target,
	}); !errors.Is(err, ErrProjectInboxRevoked) || transitioned {
		t.Fatalf("post-retry Consume A transitioned=%v err=%v", transitioned, err)
	}
	revokedList, err := inbox.ListReceipts(ctx,
		ProjectInboxScope{RootID: "root-a", TaskID: "task-term"}, ProjectInboxRevoked)
	if err != nil || len(revokedList) != 2 {
		t.Fatalf("revoked receipts = %+v err=%v, want A+B", revokedList, err)
	}
}
